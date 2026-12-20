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

const defaultAgentID = "bash"
const defaultWorkspace = "local"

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
	configPath := flags.String("config", "", "zeroloop config file (default: ~/.config/zeroloop/config.yaml)")
	modelName := flags.String("model", "", "override the default LLM model name")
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
	if *state == "" {
		*state = filepath.Join(*dir, ".zeroloop", "agent.json")
	}
	if err := os.MkdirAll(filepath.Dir(*state), 0700); err != nil {
		return err
	}

	router, defaultLLMID, err := buildRouter(settings, *modelName, clients)
	if err != nil {
		return err
	}
	executor, err := bashrunner.New(*dir, *timeout, 64*1024)
	if err != nil {
		return err
	}
	store, err := jsonstore.Open(*state)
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
		Workers: 1, Model: router, Handler: host, Store: store, Mailbox: store, Wakeups: wakequeue.New(),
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

	metaPath := sessionMetaPath(*state)
	meta, err := loadSessionMeta(metaPath)
	if err != nil {
		return err
	}
	shell := &cliShell{
		Engine: engine, Host: host, Settings: settings, Router: router,
		Meta: meta, MetaPath: metaPath, DefaultLLMID: defaultLLMID, Log: log,
		Workspace: defaultWorkspace, Clients: clients, ModelOverride: *modelName,
	}
	if _, ok := shell.Meta.Agents[defaultAgentID]; !ok {
		if err := shell.ensureAgent(ctx, defaultAgentID, defaultLLMID); err != nil {
			return err
		}
	}
	for agentID, agentMeta := range shell.Meta.Agents {
		if err := shell.ensureAgent(ctx, agentID, agentMeta.LLMID); err != nil {
			return fmt.Errorf("restore agent %q: %w", agentID, err)
		}
	}
	if shell.Meta.ActiveAgent == "" {
		shell.Meta.ActiveAgent = defaultAgentID
	}
	if err := shell.switchAgent(ctx, shell.Meta.ActiveAgent); err != nil {
		if err := shell.switchAgent(ctx, defaultAgentID); err != nil {
			return err
		}
	}
	if err := shell.saveMeta(); err != nil {
		return err
	}

	session := agentcli.Session{Engine: engine, Jobs: host, Agent: shell.Agent, Log: log}
	if *prompt != "" {
		session.Agent = shell.Agent
		if err := session.Send(ctx, rand.Text(), *prompt); err != nil {
			return err
		}
		status, err := session.Await(ctx)
		if err == nil && status.State == zeroloop.Stopped {
			return fmt.Errorf("agent is stopped; use :start or :resume in interactive mode")
		}
		return err
	}
	return terminalSession(ctx, input, shell, terminal)
}

type cliShell struct {
	Engine        zeroloop.Engine
	Host          *agentcli.Host
	Settings      cliconfig.Config
	Router        *modelRouter
	Meta          sessionMeta
	MetaPath      string
	DefaultLLMID  string
	Log           io.Writer
	Workspace     zeroloop.WorkspaceID
	Agent         zeroloop.AgentRef
	Clients       clientFactories
	ModelOverride string
}

func (s *cliShell) saveMeta() error {
	return saveSessionMeta(s.MetaPath, s.Meta)
}

func (s *cliShell) ensureAgent(ctx context.Context, agentID, llmID string) error {
	if err := validateAgentID(agentID); err != nil {
		return err
	}
	llm, err := s.Settings.LLM(llmID)
	if err != nil {
		return err
	}
	if err := s.ensureLLM(llm); err != nil {
		return err
	}
	if err := s.Router.BindAgent(zeroloop.AgentID(agentID), llmID); err != nil {
		return err
	}
	if err := s.Engine.CreateWorkspace(ctx, s.Workspace); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	ref := zeroloop.AgentRef{WorkspaceID: s.Workspace, AgentID: zeroloop.AgentID(agentID)}
	if err := s.Engine.CreateAgent(ctx, ref); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return err
	}
	if s.Meta.Agents == nil {
		s.Meta.Agents = map[string]sessionAgentMeta{}
	}
	s.Meta.Agents[agentID] = sessionAgentMeta{LLMID: llmID}
	return nil
}

func (s *cliShell) ensureLLM(llm cliconfig.LLM) error {
	s.Router.mu.RLock()
	_, ok := s.Router.byLLMID[llm.ID]
	s.Router.mu.RUnlock()
	if ok {
		return nil
	}
	override := ""
	if llm.ID == s.DefaultLLMID {
		override = s.ModelOverride
	}
	model, err := newModelFromLLM(llm, override, s.Clients)
	if err != nil {
		return fmt.Errorf("llm %q: %w", llm.ID, err)
	}
	s.Router.RegisterLLM(llm.ID, model)
	return nil
}

func (s *cliShell) switchAgent(ctx context.Context, agentID string) error {
	meta, ok := s.Meta.Agents[agentID]
	if !ok {
		return fmt.Errorf("unknown agent %q", agentID)
	}
	if err := s.Router.BindAgent(zeroloop.AgentID(agentID), meta.LLMID); err != nil {
		return err
	}
	ref := zeroloop.AgentRef{WorkspaceID: s.Workspace, AgentID: zeroloop.AgentID(agentID)}
	if _, err := s.Engine.Status(ctx, ref); err != nil {
		return err
	}
	s.Agent = ref
	s.Meta.ActiveAgent = agentID
	return nil
}

func recoverInterrupted(ctx context.Context, store zeroloop.Store, mailbox zeroloop.Mailbox, host agentcli.Recovery) error {
	refs, err := store.ListAgents(ctx)
	if err != nil {
		return err
	}
	for _, existing := range refs {
		record, err := store.Load(ctx, existing)
		if err != nil {
			return err
		}
		pending, err := mailbox.ReadAfter(ctx, existing, record.Checkpoint.ConsumedThrough)
		if err != nil {
			return err
		}
		for _, event := range host.Recover(existing, record, pending) {
			if _, err := mailbox.Append(ctx, existing, event); err != nil {
				return fmt.Errorf("record interrupted Bash call: %w", err)
			}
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

func terminalSession(ctx context.Context, input io.Reader, shell *cliShell, terminal bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := readLines(ctx, input)
	for {
		if terminal {
			fmt.Fprintf(shell.Log, "%s> ", shell.Agent.AgentID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case item, ok := <-lines:
			if !ok {
				session := agentcli.Session{Engine: shell.Engine, Jobs: shell.Host, Agent: shell.Agent, Log: shell.Log}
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
			if err := handleLine(ctx, shell, text); err != nil {
				if !terminal {
					return err
				}
				fmt.Fprintln(shell.Log, err)
			}
		}
	}
}

func handleLine(ctx context.Context, shell *cliShell, text string) error {
	session := agentcli.Session{Engine: shell.Engine, Jobs: shell.Host, Agent: shell.Agent, Log: shell.Log}
	switch {
	case text == ":status":
		status, err := shell.Engine.Status(ctx, shell.Agent)
		if err != nil {
			return err
		}
		llm := shell.Meta.Agents[string(shell.Agent.AgentID)].LLMID
		fmt.Fprintf(shell.Log, "agent=%s llm=%s %s (pending: %d)\n", shell.Agent.AgentID, llm, status.State, status.Pending)
		if status.Failure != "" {
			fmt.Fprintln(shell.Log, status.Failure)
		}
		return nil
	case text == ":llms":
		for _, llm := range shell.Settings.Summaries() {
			key := "missing"
			if llm.KeyPresent {
				key = "set"
			}
			mark := ""
			if llm.Default {
				mark = "*"
			}
			fmt.Fprintf(shell.Log, "%s%s\t%s\t%s\t%s\t%s\t%s\n",
				llm.ID, mark, llm.Provider, llm.Model, llm.BaseURL, llm.APIKeyEnv, key)
		}
		return nil
	case text == ":agents":
		for id, meta := range shell.Meta.Agents {
			mark := ""
			if id == shell.Meta.ActiveAgent {
				mark = "*"
			}
			fmt.Fprintf(shell.Log, "%s%s\tllm=%s\n", id, mark, meta.LLMID)
		}
		return nil
	case strings.HasPrefix(text, ":new-agent"):
		return newAgentCommand(ctx, shell, text)
	case strings.HasPrefix(text, ":use"):
		return useAgentCommand(ctx, shell, text)
	case text == ":jobs":
		for _, job := range shell.Host.ListJobs() {
			fmt.Fprintf(shell.Log, "%s\t%s\t%s\tstdout=%d stderr=%d\n", job.JobID, job.Status, job.Name, job.StdoutLen, job.StderrLen)
		}
		return nil
	case strings.HasPrefix(text, ":job"):
		return printJob(session, text)
	case text == ":stop":
		return shell.Engine.Stop(ctx, shell.Agent)
	case text == ":resume" || text == ":start":
		if err := shell.Engine.Resume(ctx, shell.Agent); err != nil {
			return err
		}
	default:
		if err := session.Send(ctx, rand.Text(), text); err != nil {
			return err
		}
	}
	status, err := session.Await(ctx)
	if err == nil && status.State == zeroloop.Stopped {
		fmt.Fprintln(shell.Log, "agent is stopped; use :start or :resume to continue")
	}
	return err
}

func newAgentCommand(ctx context.Context, shell *cliShell, text string) error {
	fields := strings.Fields(text)
	if len(fields) < 2 || len(fields) > 3 {
		return fmt.Errorf("usage: :new-agent <agent_id> [llm_id]")
	}
	agentID := fields[1]
	llmID := shell.DefaultLLMID
	if len(fields) == 3 {
		llmID = fields[2]
	}
	if _, exists := shell.Meta.Agents[agentID]; exists {
		return fmt.Errorf("agent %q already exists", agentID)
	}
	if err := shell.ensureAgent(ctx, agentID, llmID); err != nil {
		return err
	}
	if err := shell.switchAgent(ctx, agentID); err != nil {
		return err
	}
	if err := shell.saveMeta(); err != nil {
		return err
	}
	fmt.Fprintf(shell.Log, "created agent %s with llm %s\n", agentID, llmID)
	return nil
}

func useAgentCommand(ctx context.Context, shell *cliShell, text string) error {
	fields := strings.Fields(text)
	if len(fields) != 2 {
		return fmt.Errorf("usage: :use <agent_id>")
	}
	if err := shell.switchAgent(ctx, fields[1]); err != nil {
		return err
	}
	if err := shell.saveMeta(); err != nil {
		return err
	}
	fmt.Fprintf(shell.Log, "switched to agent %s (llm %s)\n", shell.Agent.AgentID, shell.Meta.Agents[fields[1]].LLMID)
	return nil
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
