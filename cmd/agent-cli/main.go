// agent-cli runs a local Bash agent backed by OpenAI Responses or Chat Completions.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/bashrunner"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/akzj/zeroloop/wakequeue"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

const instructions = `You are a local Bash agent. Use run_bash to start a named job in the working directory.
run_bash requires a short name the user can recognize (for example read-config or
start-server) and a command. It returns immediately with a job_id while the job
is pending, then the host starts it after a short delay. Use list_jobs to see
job_id, name, and status. Use read_job with job_id (and optional stdout/stderr
offset and size) to inspect output while a job is running or after it stops.
When a job stops, you receive a job_finished external event with exit metadata;
read_job still has the buffered stdout/stderr. After sending an answer or
starting jobs, continue if you have more work. When you have no work until the
next event, call wait last. You may send text and/or tool calls before wait, but
never call wait before other tool calls. Never claim a command succeeded until
you see job_finished or read_job status stopped with a successful exit.`

const continuation = "Continue the current agent run. If you have no remaining action before a new event, call wait last."

var ref = zeroloop.AgentRef{WorkspaceID: "local", AgentID: "bash"}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	terminal := false
	if info, err := os.Stdin.Stat(); err == nil {
		terminal = info.Mode()&os.ModeCharDevice != 0
	}
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, terminal, clientFactories{
		Responses: newResponsesClient,
		Chat:      newChatClient,
	}); err != nil && !errors.Is(err, flag.ErrHelp) && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type clientFactories struct {
	Responses func(cliconfig.Responses) (openairesponses.Client, error)
	Chat      func(cliconfig.Chat) (chatcompletions.Client, error)
}

func run(ctx context.Context, args []string, input io.Reader, out, log io.Writer, terminal bool, clients clientFactories) (err error) {
	flags := flag.NewFlagSet("agent-cli", flag.ContinueOnError)
	flags.SetOutput(log)
	dir := flags.String("dir", ".", "working directory for Bash")
	state := flags.String("state", "", "JSON state file (default: <dir>/.zeroloop/agent.json)")
	configPath := flags.String("config", "", "zeroloop config file (default: ~/.config/zeroloop/config.toml)")
	modelName := flags.String("model", "", "override the configured model")
	prompt := flags.String("prompt", "", "send one message and exit when the agent is waiting")
	timeout := flags.Duration("bash-timeout", 30*time.Second, "maximum duration per Bash command")
	startDelay := flags.Duration("bash-start-delay", 3*time.Second, "max random delay before a bash job leaves pending (uniform in [0, delay])")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	settings, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if settings.Provider == "" {
		settings.Provider = cliconfig.ProviderResponses
	}
	endpoint := settings.ActiveEndpoint()
	if *modelName == "" {
		*modelName = endpoint.Model
		if *modelName == "" {
			*modelName = defaultModel(settings.Provider)
		}
	}

	executor, err := bashrunner.New(*dir, *timeout, 64*1024)
	if err != nil {
		return err
	}
	if *state == "" {
		*state = filepath.Join(*dir, ".zeroloop", "agent.json")
	}
	if err := os.MkdirAll(filepath.Dir(*state), 0700); err != nil {
		return err
	}
	store, err := jsonstore.Open(*state)
	if err != nil {
		return err
	}
	model, err := newModel(settings, *modelName, clients)
	if err != nil {
		return err
	}
	host := agentcli.NewHost(executor, out, agentcli.HostOptions{
		StartDelay:          *startDelay,
		RandomizeStartDelay: true,
		Color:               colorEnabled(out),
	})
	if err := recoverInterrupted(ctx, store, store, host); err != nil {
		return err
	}
	engine, err := zeroloop.New(ctx, zeroloop.Options{
		Workers: 1, Model: model, Handler: host, Store: store, Mailbox: store, Wakeups: wakequeue.New(),
	})
	if err != nil {
		return err
	}
	host.SetPoster(engine)
	jobsCtx, cancelJobs := context.WithCancel(ctx)
	jobsDone := make(chan struct{})
	go func() {
		defer close(jobsDone)
		host.Run(jobsCtx)
	}()
	defer func() {
		cancelJobs()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, engine.Close(shutdown))
		select {
		case <-jobsDone:
		case <-shutdown.Done():
			err = errors.Join(err, shutdown.Err())
		}
	}()

	if err := engine.CreateWorkspace(ctx, ref.WorkspaceID); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	if err := engine.CreateAgent(ctx, ref); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	session := agentcli.Session{Engine: engine, Jobs: host, Agent: ref, Log: log}
	if *prompt != "" {
		if err := session.Send(ctx, rand.Text(), *prompt); err != nil {
			return err
		}
		status, err := session.Await(ctx)
		if err == nil && status.State == zeroloop.Stopped {
			return fmt.Errorf("agent is stopped; use :start or :resume in interactive mode")
		}
		return err
	}
	return terminalSession(ctx, input, session, terminal)
}

func recoverInterrupted(ctx context.Context, store zeroloop.Store, mailbox zeroloop.Mailbox, host agentcli.Recovery) error {
	refs, err := store.ListAgents(ctx)
	if err != nil {
		return err
	}
	for _, existing := range refs {
		if existing != ref {
			return fmt.Errorf("state file contains an agent other than %s/%s", ref.WorkspaceID, ref.AgentID)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	record, err := store.Load(ctx, ref)
	if err != nil {
		return err
	}
	pending, err := mailbox.ReadAfter(ctx, ref, record.Checkpoint.ConsumedThrough)
	if err != nil {
		return err
	}
	for _, event := range host.Recover(ref, record, pending) {
		if _, err := mailbox.Append(ctx, ref, event); err != nil {
			return fmt.Errorf("record interrupted Bash call: %w", err)
		}
	}
	return nil
}

func colorEnabled(out io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	file, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func loadConfig(path string) (cliconfig.Config, error) {
	if path != "" {
		return cliconfig.Read(path)
	}
	path, err := cliconfig.DefaultPath()
	if err != nil {
		return cliconfig.Config{}, err
	}
	config, err := cliconfig.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return cliconfig.Config{}, nil
	}
	return config, err
}

func newModel(settings cliconfig.Config, modelName string, clients clientFactories) (zeroloop.Model, error) {
	bashTool := map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"name", "command"},
		"properties": map[string]any{
			"name":    map[string]any{"type": "string", "description": "Short label for the job (what it is doing)."},
			"command": map[string]any{"type": "string", "description": "Bash command to run."},
		},
	}
	listJobsTool := map[string]any{
		"type": "object", "additionalProperties": false, "properties": map[string]any{}, "required": []string{},
	}
	// Strict tool schemas require every property key to appear in required.
	readJobTool := map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"job_id", "stdout_offset", "stdout_size", "stderr_offset", "stderr_size"},
		"properties": map[string]any{
			"job_id":        map[string]any{"type": "string"},
			"stdout_offset": map[string]any{"type": "integer", "minimum": 0, "description": "Byte offset into stdout; use 0 for the start."},
			"stdout_size":   map[string]any{"type": "integer", "minimum": 0, "description": "Max stdout bytes to return; 0 means through the end."},
			"stderr_offset": map[string]any{"type": "integer", "minimum": 0, "description": "Byte offset into stderr; use 0 for the start."},
			"stderr_size":   map[string]any{"type": "integer", "minimum": 0, "description": "Max stderr bytes to return; 0 means through the end."},
		},
	}
	waitParams := map[string]any{
		"type": "object", "additionalProperties": false, "properties": map[string]any{},
		"required": []string{},
	}
	switch settings.Provider {
	case cliconfig.ProviderChat:
		if clients.Chat == nil {
			return nil, fmt.Errorf("chat provider is not configured")
		}
		client, err := clients.Chat(settings.Chat)
		if err != nil {
			return nil, err
		}
		return chatcompletions.New(client, chatcompletions.Options{
			Model: modelName, Instructions: instructions, ContinuationInstruction: continuation,
			WaitToolName: "wait", BackgroundReceipts: settings.Chat.BackgroundReceipts,
			Tools: []chatcompletions.Tool{
				{Name: agentcli.BashTool, Description: "Start a named Bash job; returns job_id immediately.", Async: true, Parameters: bashTool},
				{Name: agentcli.ListJobsTool, Description: "List jobs with job_id, name, and status.", Parameters: listJobsTool},
				{Name: agentcli.ReadJobTool, Description: "Read one job's status and a stdout/stderr window. Always pass stdout/stderr offset and size (0 size means through the end).", Parameters: readJobTool},
				{Name: "wait", Description: "Yield until the next external event. Call last in the response.", Parameters: waitParams},
			},
		})
	default:
		if clients.Responses == nil {
			return nil, fmt.Errorf("responses provider is not configured")
		}
		client, err := clients.Responses(settings.Responses)
		if err != nil {
			return nil, err
		}
		return openairesponses.New(client, openairesponses.Options{
			RemoteStoreResponses: settings.Responses.RemoteStoreResponses,
			Model:                modelName, Instructions: instructions, ContinuationInstruction: continuation,
			WaitToolName: "wait", BackgroundReceipts: settings.Responses.BackgroundReceipts,
			Tools: []openairesponses.Tool{
				{Name: agentcli.BashTool, Description: "Start a named Bash job; returns job_id immediately.", Async: true, Parameters: bashTool},
				{Name: agentcli.ListJobsTool, Description: "List jobs with job_id, name, and status.", Parameters: listJobsTool},
				{Name: agentcli.ReadJobTool, Description: "Read one job's status and a stdout/stderr window. Always pass stdout/stderr offset and size (0 size means through the end).", Parameters: readJobTool},
				{Name: "wait", Description: "Yield until the next external event. Call last in the response.", Parameters: waitParams},
			},
		})
	}
}

func openaiOptions(endpoint cliconfig.Endpoint, label string) ([]option.RequestOption, error) {
	var options []option.RequestOption
	if endpoint.BaseURL != "" {
		options = append(options, option.WithBaseURL(endpoint.BaseURL))
	}
	if endpoint.APIKeyEnv != "" {
		key := os.Getenv(endpoint.APIKeyEnv)
		if key == "" {
			return nil, fmt.Errorf("configured %s provider requires %s", label, endpoint.APIKeyEnv)
		}
		options = append(options, option.WithAPIKey(key))
	}
	return options, nil
}

func newResponsesClient(settings cliconfig.Responses) (openairesponses.Client, error) {
	options, err := openaiOptions(settings.Endpoint, "Responses")
	if err != nil {
		return nil, err
	}
	client := openai.NewClient(options...)
	return &client.Responses, nil
}

func newChatClient(settings cliconfig.Chat) (chatcompletions.Client, error) {
	options, err := openaiOptions(settings.Endpoint, "chat")
	if err != nil {
		return nil, err
	}
	client := openai.NewClient(options...)
	return &client.Chat.Completions, nil
}

func defaultModel(provider string) string {
	if model := os.Getenv("OPENAI_MODEL"); model != "" {
		return model
	}
	if provider == cliconfig.ProviderChat {
		if model := os.Getenv("DEEPSEEK_MODEL"); model != "" {
			return model
		}
		return "deepseek-chat"
	}
	return "gpt-6-astra"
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

func terminalSession(ctx context.Context, input io.Reader, session agentcli.Session, terminal bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := readLines(ctx, input)
	for {
		if terminal {
			fmt.Fprint(session.Log, "agent> ")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case item, ok := <-lines:
			if !ok {
				_, err := session.Await(ctx)
				return err
			}
			if item.err != nil {
				return item.err
			}
			text := strings.TrimSpace(item.text)
			if text == "" {
				continue
			}
			if text == ":quit" {
				return nil
			}
			if err := handleLine(ctx, session, text); err != nil {
				if !terminal {
					return err
				}
				fmt.Fprintln(session.Log, err)
			}
		}
	}
}

func handleLine(ctx context.Context, session agentcli.Session, text string) error {
	switch {
	case text == ":status":
		status, err := session.Engine.Status(ctx, session.Agent)
		if err != nil {
			return err
		}
		fmt.Fprintf(session.Log, "%s (pending: %d)\n", status.State, status.Pending)
		if status.Failure != "" {
			fmt.Fprintln(session.Log, status.Failure)
		}
		return nil
	case text == ":jobs":
		for _, job := range session.Jobs.ListJobs() {
			fmt.Fprintf(session.Log, "%s\t%s\t%s\tstdout=%d stderr=%d\n", job.JobID, job.Status, job.Name, job.StdoutLen, job.StderrLen)
		}
		return nil
	case strings.HasPrefix(text, ":job"):
		return printJob(session, text)
	case text == ":stop":
		return session.Engine.Stop(ctx, session.Agent)
	case text == ":resume" || text == ":start":
		if err := session.Engine.Resume(ctx, session.Agent); err != nil {
			return err
		}
	default:
		if err := session.Send(ctx, rand.Text(), text); err != nil {
			return err
		}
	}
	status, err := session.Await(ctx)
	if err == nil && status.State == zeroloop.Stopped {
		fmt.Fprintln(session.Log, "agent is stopped; use :start or :resume to continue")
	}
	return err
}

func printJob(session agentcli.Session, text string) error {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return fmt.Errorf("usage: :job <job_id> [stdout_offset] [stdout_size]")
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
