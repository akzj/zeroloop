// Package workerhub distributes registered tasks to outbound HTTPS workers.
package workerhub

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/remoteexec"
	"github.com/akzj/zeroloop/internal/servicehttp"
)

const capacity = 32 // outstanding jobs per configured identity
const resultLimit = 1024 * 1024

type WorkerConfig struct {
	TokenEnv string   `json:"token_env"`
	Tasks    []string `json:"tasks"`
}

type Assignment struct {
	ID       string    `json:"id"`
	Task     string    `json:"task"`
	Deadline time.Time `json:"deadline"`
}

type completion struct {
	ID     string            `json:"id"`
	Result remoteexec.Result `json:"result"`
}

type job struct {
	Assignment
	ctx     context.Context
	claimed bool
	done    chan remoteexec.Result
}

type worker struct {
	token  string
	jobs   map[string]*job
	queue  []*job
	notify chan struct{}
}

type route struct {
	worker *worker
	task   string
}

type Hub struct {
	mu      sync.Mutex
	workers map[string]*worker
	routes  map[string]route
}

func Load(path string) (*Hub, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var cfg struct {
		Workers map[string]WorkerConfig `json:"workers"`
	}
	if err := servicehttp.Decode(f, 128*1024, &cfg); err != nil {
		return nil, err
	}
	return New(cfg.Workers)
}

func New(config map[string]WorkerConfig) (*Hub, error) {
	if len(config) == 0 || len(config) > 128 {
		return nil, fmt.Errorf("configure 1–128 worker identities")
	}
	h := &Hub{workers: make(map[string]*worker), routes: make(map[string]route)}
	tokens := make(map[string]bool)
	for id, c := range config {
		if !remoteexec.ValidTask(id) || len(c.Tasks) == 0 || len(c.Tasks) > 128 {
			return nil, fmt.Errorf("invalid worker identity %q or task list", id)
		}
		token, err := servicehttp.Token(c.TokenEnv)
		if err != nil {
			return nil, err
		}
		if tokens[token] {
			return nil, fmt.Errorf("worker credentials must be distinct")
		}
		tokens[token] = true
		w := &worker{token: token, jobs: make(map[string]*job), notify: make(chan struct{}, 1)}
		h.workers[id] = w
		for _, task := range c.Tasks {
			qualified := id + "." + task
			if !remoteexec.ValidTask(task) || len(qualified) > 128 || h.routes[qualified].worker != nil {
				return nil, fmt.Errorf("invalid or duplicate qualified task %q", qualified)
			}
			h.routes[qualified] = route{w, task}
		}
	}
	return h, nil
}

func (h *Hub) Tasks() []string {
	tasks := make([]string, 0, len(h.routes))
	for task := range h.routes {
		tasks = append(tasks, task)
	}
	sort.Strings(tasks)
	return tasks
}

// Run submits one task. A claimed task is never requeued: after delivery,
// controller timeout means the outcome is unknown, not safe to retry.
func (h *Hub) Run(ctx context.Context, task string) remoteexec.Result {
	r, ok := h.routes[task]
	if !ok {
		return remoteexec.Result{Error: "task is not registered on the hub"}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return remoteexec.Result{Error: "hub dispatch requires a deadline"}
	}
	if ctx.Err() != nil {
		return remoteexec.Result{Error: "dispatch canceled before delivery"}
	}
	j := &job{Assignment: Assignment{ID: rand.Text(), Task: r.task, Deadline: deadline}, ctx: ctx, done: make(chan remoteexec.Result, 1)}
	w := r.worker
	h.mu.Lock()
	if len(w.jobs) >= capacity {
		h.mu.Unlock()
		return remoteexec.Result{Error: "worker queue is full"}
	}
	w.jobs[j.ID] = j
	w.queue = append(w.queue, j)
	signal(w)
	h.mu.Unlock()
	select {
	case result := <-j.done:
		return result
	case <-ctx.Done():
		h.mu.Lock()
		defer h.mu.Unlock()
		select {
		case result := <-j.done:
			return result
		default:
		}
		delete(w.jobs, j.ID)
		for i, q := range w.queue {
			if q == j {
				copy(w.queue[i:], w.queue[i+1:])
				w.queue[len(w.queue)-1] = nil
				w.queue = w.queue[:len(w.queue)-1]
				break
			}
		}
		if j.claimed {
			return remoteexec.Result{Error: "worker deadline or cancellation after dispatch; remote outcome unknown"}
		}
		return remoteexec.Result{Error: "worker deadline or cancellation before dispatch"}
	}
}

func signal(w *worker) {
	select {
	case w.notify <- struct{}{}:
	default:
	}
}

func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/workers/{id}/claim", h.claim)
	mux.HandleFunc("POST /v1/workers/{id}/result", h.result)
	return mux
}

func (h *Hub) authenticate(w http.ResponseWriter, r *http.Request) *worker {
	worker := h.workers[r.PathValue("id")]
	if worker == nil || !servicehttp.Authorized(r, worker.token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil
	}
	return worker
}

func (h *Hub) claim(out http.ResponseWriter, r *http.Request) {
	w := h.authenticate(out, r)
	if w == nil {
		return
	}
	wait, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	for {
		if wait.Err() != nil {
			out.WriteHeader(http.StatusNoContent)
			return
		}
		h.mu.Lock()
		if len(w.queue) > 0 {
			j := w.queue[0]
			w.queue[0] = nil
			w.queue = w.queue[1:]
			if j.ctx.Err() == nil && time.Now().Before(j.Deadline) && w.jobs[j.ID] == j {
				j.claimed = true
				if len(w.queue) > 0 {
					signal(w)
				}
				h.mu.Unlock()
				out.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(out).Encode(j.Assignment)
				return
			}
			h.mu.Unlock()
			continue
		}
		h.mu.Unlock()
		select {
		case <-wait.Done():
			out.WriteHeader(http.StatusNoContent)
			return
		case <-w.notify:
		}
	}
}

func (h *Hub) result(out http.ResponseWriter, r *http.Request) {
	w := h.authenticate(out, r)
	if w == nil {
		return
	}
	var report completion
	if err := servicehttp.Decode(r.Body, resultLimit, &report); err != nil || !validResult(report.Result) {
		http.Error(out, "invalid task result", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	j := w.jobs[report.ID]
	if j == nil || !j.claimed || j.ctx.Err() != nil || !time.Now().Before(j.Deadline) {
		h.mu.Unlock()
		http.Error(out, "assignment no longer active", http.StatusConflict)
		return
	}
	delete(w.jobs, j.ID)
	j.done <- report.Result
	h.mu.Unlock()
	out.WriteHeader(http.StatusNoContent)
}

func validResult(r remoteexec.Result) bool {
	return r.Version == 1 && len(r.Stdout) <= remoteexec.MaxOutput && len(r.Stderr) <= remoteexec.MaxOutput && len(r.Error) <= 1024 &&
		((r.Error != "" && r.ExitCode == nil) || (r.Error == "" && r.ExitCode != nil && *r.ExitCode >= 0 && *r.ExitCode <= 255))
}
