// agent-cli runs a local Bash agent with a CLI and optional WebUI.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/apphost"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/webui"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/workerhub"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	terminal := false
	if info, err := os.Stdin.Stat(); err == nil {
		terminal = info.Mode()&os.ModeCharDevice != 0
	}
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, terminal, apphost.DefaultClients()); err != nil &&
		!errors.Is(err, flag.ErrHelp) && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, input io.Reader, out, log io.Writer, terminal bool, clients apphost.ClientFactories) error {
	mode := "cli"
	if len(args) > 0 {
		switch args[0] {
		case "cli", "webui":
			mode = args[0]
			args = args[1:]
		}
	}

	name := "agent-cli"
	if mode != "cli" {
		name = "agent-cli " + mode
	}
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(log)
	dir := flags.String("dir", ".", "working directory for Bash")
	state := flags.String("state", "", "JSON state file (default: <dir>/.zeroloop/agent.json)")
	configPath := flags.String("config", "", "zeroloop config file (default: ~/.config/zeroloop/config.yaml)")
	hubConfig := flags.String("worker-hub-config", "", "worker identity and task registry JSON")
	hubAddr := flags.String("worker-hub-addr", "", "HTTPS address for outbound worker connections")
	hubCert := flags.String("worker-hub-tls-cert", "", "worker listener certificate")
	hubKey := flags.String("worker-hub-tls-key", "", "worker listener private key")
	inferenceURL := flags.String("inference-url", "", "pin all models to this inference HTTPS base URL (/v1)")
	inferenceCA := flags.String("inference-ca", "", "optional PEM CA file for the inference service")
	inferenceTokenEnv := flags.String("inference-token-env", "", "inference token environment variable (default ZEROLOOP_INFERENCE_TOKEN)")
	workerTarget := flags.String("worker-target", "", "OpenSSH alias for remote tasks (disables local Bash)")
	workerTaskList := flags.String("worker-tasks", "", "comma-separated registered task IDs available to the agent")
	modelName := flags.String("model", "", "override the default LLM model name")
	prompt := flags.String("prompt", "", "send one message and exit when the agent is waiting (cli only)")
	timeout := flags.Duration("bash-timeout", 30*time.Second, "maximum duration per Bash command")
	syncWait := flags.Duration("bash-sync-wait", 3*time.Second, "wait this long for run_bash to finish before returning a job_id (0 = always async)")
	addr := flags.String("addr", "127.0.0.1:8787", "HTTP listen address (webui only)")
	uiPath := flags.String("ui", "", "path to index.html for live serve/hot-reload (default: auto-discover)")
	noHot := flags.Bool("no-hot", false, "disable HTML hot-reload (webui only)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if mode == "webui" && *prompt != "" {
		return fmt.Errorf("-prompt is only supported in cli mode")
	}

	var hub *workerhub.Hub
	if *hubConfig != "" || *hubAddr != "" || *hubCert != "" || *hubKey != "" {
		if *hubConfig == "" || *hubAddr == "" || *hubCert == "" || *hubKey == "" {
			return fmt.Errorf("worker hub requires config, HTTPS address, certificate and key")
		}
		var err error
		hub, err = workerhub.Load(*hubConfig)
		if err != nil {
			return fmt.Errorf("worker hub: %w", err)
		}
	}
	var workerTasks []string
	if *workerTaskList != "" {
		workerTasks = strings.Split(*workerTaskList, ",")
	}
	app, err := apphost.Open(ctx, apphost.Options{
		Dir: *dir, StatePath: *state, ConfigPath: *configPath, ModelOverride: *modelName,
		WorkerTarget: *workerTarget, WorkerTasks: workerTasks, WorkerHub: hub,
		Inference:   apphost.InferenceOptions{URL: *inferenceURL, TokenEnv: *inferenceTokenEnv, CAFile: *inferenceCA},
		BashTimeout: *timeout, SyncWait: *syncWait, Output: out, Log: log,
		Color: apphost.ColorEnabled(out), Clients: clients,
	})
	if err != nil {
		return err
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Close(shutdown)
	}()

	serve := func(ctx context.Context) error {
		switch mode {
		case "webui":
			return webui.New(app, webui.Options{
				Addr: *addr, IndexHTML: *uiPath, DisableHotReload: *noHot,
			}).ListenAndServe(ctx)
		default:
			return runCLI(ctx, app, input, *prompt, terminal)
		}
	}
	if hub == nil {
		return serve(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workerDone := make(chan error, 1)
	go func() {
		err := servicehttp.Serve(ctx, *hubAddr, *hubCert, *hubKey, hub.Handler())
		workerDone <- err
		cancel()
	}()
	err = serve(ctx)
	cancel()
	if hubErr := <-workerDone; hubErr != nil && !errors.Is(hubErr, context.Canceled) {
		return fmt.Errorf("worker listener: %w", hubErr)
	}
	return err
}

func runCLI(ctx context.Context, app *apphost.App, input io.Reader, prompt string, terminal bool) error {
	if prompt != "" {
		if err := app.Send(ctx, prompt); err != nil {
			return err
		}
		status, err := app.RunToIdle(ctx)
		if err == nil && status.State == zeroloop.Stopped {
			return fmt.Errorf("agent is stopped; use /start or /resume in interactive mode")
		}
		return err
	}
	return terminalSession(ctx, input, app, terminal)
}

type line struct {
	text string
	err  error
}

func readLines(ctx context.Context, input io.Reader) <-chan line {
	lines := make(chan line)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 4096), 1024*1024)
		for scanner.Scan() {
			select {
			case lines <- line{text: scanner.Text()}:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case lines <- line{err: err}:
			case <-ctx.Done():
			}
		}
	}()
	return lines
}

func terminalSession(ctx context.Context, input io.Reader, app *apphost.App, terminal bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := readLines(ctx, input)
	for {
		if terminal {
			fmt.Fprintf(app.Log, "%s> ", app.Active().AgentID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case item, ok := <-lines:
			if !ok {
				if app.Active().AgentID == "" {
					return nil
				}
				_, err := app.RunToIdle(ctx)
				return err
			}
			if item.err != nil {
				return item.err
			}
			text := strings.TrimSpace(item.text)
			if text == "" {
				continue
			}
			if text == "/quit" {
				return nil
			}
			if err := handleLine(ctx, app, text); err != nil {
				if !terminal {
					return err
				}
				fmt.Fprintln(app.Log, err)
			}
		}
	}
}

func handleLine(ctx context.Context, app *apphost.App, text string) error {
	if strings.HasPrefix(text, "/") {
		return handleCommand(ctx, app, text)
	}
	if err := app.Send(ctx, text); err != nil {
		return err
	}
	status, err := app.RunToIdle(ctx)
	if err == nil && status.State == zeroloop.Stopped {
		fmt.Fprintln(app.Log, "agent is stopped; use /start or /resume to continue")
	}
	return err
}

func handleCommand(ctx context.Context, app *apphost.App, text string) error {
	session := app.Session()
	fields := strings.Fields(text)
	cmd := text
	if len(fields) > 0 {
		cmd = fields[0]
	}
	switch {
	case cmd == "/status":
		if session.Agent.AgentID == "" {
			fmt.Fprintf(app.Log, "workspace=%s has no agents; use /new-agent <agent_id> [llm_id]\n", session.Agent.WorkspaceID)
			return nil
		}
		status, err := app.Engine.Status(ctx, session.Agent)
		if err != nil {
			return err
		}
		view := app.SessionView()
		fmt.Fprintf(app.Log, "agent=%s llm=%s %s (pending: %d)\n", app.Active().AgentID, view["llm_id"], status.State, status.Pending)
		if status.Failure != "" {
			fmt.Fprintln(app.Log, status.Failure)
		}
		return nil
	case cmd == "/llms":
		for _, llm := range app.Settings.Summaries() {
			key := "missing"
			if llm.KeyPresent {
				key = "set"
			}
			mark := ""
			if llm.Default {
				mark = "*"
			}
			effort := ""
			if llm.ReasoningEffort != "" {
				effort = "\treasoning_effort=" + llm.ReasoningEffort
			}
			if llm.ReasoningEfforts != nil {
				effort += "\treasoning_efforts=[" + strings.Join(llm.ReasoningEfforts, ",") + "]"
			}
			fmt.Fprintf(app.Log, "%s%s\t%s\t%s\t%s\t%s\t%s%s\n",
				llm.ID, mark, llm.Provider, llm.Model, llm.BaseURL, llm.APIKeyEnv, key, effort)
		}
		return nil
	case cmd == "/agents":
		for _, row := range app.AgentsView() {
			mark := ""
			if row["active"] == true {
				mark = "*"
			}
			fmt.Fprintf(app.Log, "%s%s\tllm=%s\n", row["id"], mark, row["llm_id"])
		}
		return nil
	case cmd == "/new-agent":
		return newAgentCommand(ctx, app, text)
	case cmd == "/use":
		return useAgentCommand(ctx, app, text)
	case cmd == "/jobs":
		for _, job := range app.Session().Jobs.ListJobs() {
			fmt.Fprintf(app.Log, "%s\t%s\t%s\tstdout=%d stderr=%d\n", job.JobID, job.Status, job.Name, job.StdoutLen, job.StderrLen)
		}
		return nil
	case cmd == "/job":
		return printJob(session, text)
	case cmd == "/stop":
		return app.Engine.Stop(ctx, app.Active())
	case cmd == "/resume" || cmd == "/start":
		if err := app.Engine.Resume(ctx, app.Active()); err != nil {
			return err
		}
		status, err := app.RunToIdle(ctx)
		if err == nil && status.State == zeroloop.Stopped {
			fmt.Fprintln(app.Log, "agent is stopped; use /start or /resume to continue")
		}
		return err
	case cmd == "/compact":
		result, err := app.Compact(ctx, app.Active())
		if err != nil {
			return err
		}
		fmt.Fprintf(app.Log, "compacted: context_from=%d dropped=%d dump=%s\n",
			result.ContextFrom, result.Details.DroppedCount, result.DumpDir)
		return nil
	case cmd == "/help":
		fmt.Fprintln(app.Log, strings.TrimSpace(`
/llms
/agents
/new-agent <agent_id> [llm_id]
/use <agent_id>
/status
/jobs
/job <job_id> [stdout_offset] [stdout_size]
/compact
/stop
/start
/resume
/quit
/help`))
		return nil
	default:
		return fmt.Errorf("unknown command %q; try /help", text)
	}
}

func newAgentCommand(ctx context.Context, app *apphost.App, text string) error {
	fields := strings.Fields(text)
	if len(fields) < 2 || len(fields) > 3 {
		return fmt.Errorf("usage: /new-agent <agent_id> [llm_id]")
	}
	agentID := fields[1]
	llmID := app.DefaultLLMID
	if len(fields) == 3 {
		llmID = fields[2]
	}
	if err := app.NewAgent(ctx, agentID, llmID); err != nil {
		return err
	}
	fmt.Fprintf(app.Log, "created agent %s with llm %s\n", agentID, llmID)
	return nil
}

func useAgentCommand(ctx context.Context, app *apphost.App, text string) error {
	fields := strings.Fields(text)
	if len(fields) != 2 {
		return fmt.Errorf("usage: /use <agent_id>")
	}
	if err := app.SwitchAgent(ctx, fields[1]); err != nil {
		return err
	}
	if err := app.SaveMeta(); err != nil {
		return err
	}
	view := app.SessionView()
	fmt.Fprintf(app.Log, "switched to agent %s (llm %s)\n", app.Active().AgentID, view["llm_id"])
	return nil
}

func printJob(session agentcli.Session, text string) error {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return fmt.Errorf("usage: /job <job_id> [stdout_offset] [stdout_size]")
	}
	req := agentcli.JobReadRequest{JobID: fields[1]}
	if len(fields) >= 3 {
		if _, err := fmt.Sscanf(fields[2], "%d", &req.StdoutOffset); err != nil {
			return fmt.Errorf("stdout_offset: %w", err)
		}
	}
	if len(fields) >= 4 {
		if _, err := fmt.Sscanf(fields[3], "%d", &req.StdoutSize); err != nil {
			return fmt.Errorf("stdout_size: %w", err)
		}
	}
	snap, err := session.Jobs.ReadJob(req)
	if err != nil {
		return err
	}
	fmt.Fprintf(session.Log, "job_id=%s name=%q status=%s\n", snap.JobID, snap.Name, snap.Status)
	if snap.ExitCode != nil {
		fmt.Fprintf(session.Log, "exit_code=%d\n", *snap.ExitCode)
	}
	if snap.Error != "" {
		fmt.Fprintf(session.Log, "error=%s\n", snap.Error)
	}
	fmt.Fprintf(session.Log, "stdout[%d:%d]/%d:\n%s\n", snap.StdoutOffset, snap.StdoutOffset+snap.StdoutSize, snap.StdoutLen, snap.Stdout)
	if snap.Stderr != "" || snap.StderrLen > 0 {
		fmt.Fprintf(session.Log, "stderr[%d:%d]/%d:\n%s\n", snap.StderrOffset, snap.StderrOffset+snap.StderrSize, snap.StderrLen, snap.Stderr)
	}
	return nil
}
