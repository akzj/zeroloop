package store

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/jsonfile"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

type dayKey struct {
	sp.ChatRef
	Day string
}

type usageKey struct {
	Owner centerpolicy.Subject
	sp.ChatRef
	Day, Model, Purpose string
}
type usageEntry struct {
	Owner  centerpolicy.Subject
	Worker string
	Record sp.UsageRecord
}

func (j *JSON) indexUsage(e usageEntry) {
	r := e.Record
	if !r.RunStarted.IsZero() {
		key := runKey{r.ChatRef, r.RunStarted.UTC()}
		totals := j.runs[key]
		totals.Add(r.Totals())
		j.runs[key] = totals
	}
	k := usageKey{e.Owner, r.ChatRef, sp.UsageDay(r.Created), r.Model, r.Purpose}
	for _, ref := range []sp.ChatRef{r.ChatRef, {WorkspaceID: r.WorkspaceID}} {
		d := dayKey{ref, k.Day}
		t := j.daily[d]
		t.Add(r.Totals())
		j.daily[d] = t
	}
	v := j.usage[k]
	v.Add(r.Totals())
	j.usage[k] = v
}

// One immutable file per attempt is both the deduplication receipt and the
// authoritative ledger. Daily aggregates are rebuilt without touching dispatch.
func (j *JSON) openUsage() error {
	j.daily = make(map[dayKey]sp.Totals)
	j.runs = make(map[runKey]sp.Totals)
	j.usage = make(map[usageKey]sp.Totals)
	dir := j.path + ".usage"
	if err := jsonfile.MakeDir(dir); err != nil {
		return err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		var e usageEntry
		if err := jsonfile.Read(filepath.Join(dir, f.Name()), &e); err != nil {
			return err
		}
		if e.Record.ID+".json" != f.Name() || !validUsage(e.Record) {
			return sp.ErrInvalid
		}
		j.indexUsage(e)
	}
	return nil
}
func validUsage(r sp.UsageRecord) bool {
	return validID.MatchString(r.ID) && validID.MatchString(r.WorkspaceID) && validID.MatchString(r.AgentID) && r.Model != "" && len(r.Model) <= 256 &&
		(r.Purpose == "inference" || r.Purpose == "intent" || r.Purpose == "selection") && (r.Status == "completed" || r.Status == "failed" || r.Status == "unknown") &&
		r.Attempt > 0 && r.Duration >= 0 && !r.Created.IsZero() && r.Input >= 0 && r.Output >= 0 && r.Total >= 0 && r.Total <= 1<<40 && r.Input <= r.Total && r.Output <= r.Total &&
		(r.Cached == nil || *r.Cached >= 0 && *r.Cached <= r.Input) && (r.Reasoning == nil || *r.Reasoning >= 0 && *r.Reasoning <= r.Output)
}
func addUsage(m map[string]sp.Totals, k string, v sp.Totals) { a := m[k]; a.Add(v); m[k] = a }
func (j *JSON) Usage(ctx context.Context, q sp.UsageQuery) (out sp.UsageReport, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err = j.check(ctx); err != nil {
		return
	}
	if q.Record != nil {
		r := *q.Record
		if !validUsage(r) || q.Worker == "" {
			return out, sp.ErrInvalid
		}
		ws, err := j.readWorkspace(r.WorkspaceID)
		if err != nil {
			return out, err
		}
		if !j.workerOwnsWorkspace(ws, q.Worker) {
			return out, sp.ErrFenced
		}
		if _, err := ws.agent(r.AgentID); err != nil {
			return out, err
		}
		e := usageEntry{ws.Owner, q.Worker, r}
		path := filepath.Join(j.path+".usage", r.ID+".json")
		var prior usageEntry
		if err := jsonfile.Read(path, &prior); err == nil {
			if prior.Owner != ws.Owner || !reflect.DeepEqual(prior.Record, r) {
				return out, sp.ErrConflict
			}
			return out, nil
		} else if !os.IsNotExist(err) {
			return out, sp.ErrUnavailable
		}
		if err := jsonfile.Write(path, e); err != nil {
			j.poisoned = true
			return out, sp.ErrUnavailable
		}
		j.indexUsage(e)
		return out, nil
	}
	if !validSubject(q.Owner) {
		return out, sp.ErrInvalid
	}
	if q.WorkspaceID != "" {
		ws, err := j.readWorkspace(q.WorkspaceID)
		if err != nil {
			return out, err
		}
		if ws.Owner != q.Owner {
			return out, sp.ErrNotFound
		}
		if q.AgentID != "" {
			if _, err := ws.agent(q.AgentID); err != nil {
				return out, err
			}
		}
	}
	today := sp.UsageDay(j.now())
	if q.From == "" {
		q.From = today
	}
	if q.To == "" {
		q.To = today
	}
	for _, v := range []string{q.From, q.To} {
		if _, err := time.Parse(time.DateOnly, v); err != nil {
			return out, sp.ErrInvalid
		}
	}
	if q.From > q.To {
		return out, sp.ErrInvalid
	}
	out.Days = map[string]sp.Totals{}
	out.Models = map[string]sp.Totals{}
	out.Workspaces = map[string]sp.Totals{}
	out.Agents = map[string]sp.Totals{}
	out.Purposes = map[string]sp.Totals{}
	for k, v := range j.usage {
		if k.Owner != q.Owner || q.WorkspaceID != "" && q.WorkspaceID != k.WorkspaceID || q.AgentID != "" && q.AgentID != k.AgentID {
			continue
		}
		out.Lifetime.Add(v)
		if k.Day == today {
			out.Today.Add(v)
		}
		if k.Day < q.From || k.Day > q.To {
			continue
		}
		out.Totals.Add(v)
		addUsage(out.Days, k.Day, v)
		addUsage(out.Models, k.Model, v)
		addUsage(out.Purposes, k.Purpose, v)
		addUsage(out.Workspaces, k.WorkspaceID, v)
		addUsage(out.Agents, k.WorkspaceID+"/"+k.AgentID, v)
	}
	return out, nil
}
