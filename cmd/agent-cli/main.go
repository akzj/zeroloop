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
	"github.com/akzj/zeroloop/internal/agentcli"
	"github.com/akzj/zeroloop/internal/bashrunner"
	"github.com/akzj/zeroloop/internal/cliconfig"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/akzj/zeroloop/wakequeue"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

const instructions = `You are a local Bash agent. Use run_bash when the user asks you to run a command
or to inspect or work on files. Run commands in the provided working directory.
run_bash is asynchronous. Its stdout, stderr, exit code, and errors arrive later.
After sending an answer or issuing commands, continue independently if you have
more work. When you have no work until the next event, call wait as the final
action in that response. You may send assistant text and/or tool calls before
wait, but never call wait before other tool calls. If a command is pending and
you need the result, call wait last. Never claim a command succeeded until you
receive its result.`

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
	host := agentcli.NewHost(executor, out)
	if err := recoverInterrupted(ctx, store, store, host); err != nil {
		return err
	}
	engine, err := zeroloop.New(ctx, zeroloop.Options{
		Workers: 1, Model: model, Handler: host, Store: store, Mailbox: store, Wakeups: wakequeue.New(),
	})
	if err != nil {
		return err
	}
	jobsCtx, cancelJobs := context.WithCancel(ctx)
	jobsDone := make(chan struct{})
	go func() {
		defer close(jobsDone)
		host.Run(jobsCtx, engine)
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
		"required":   []string{"command"},
		"properties": map[string]any{"command": map[string]any{"type": "string"}},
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
				{Name: agentcli.BashTool, Description: "Start a Bash command in the working directory.", Async: true, Parameters: bashTool},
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
				{Name: agentcli.BashTool, Description: "Start a Bash command in the working directory.", Async: true, Parameters: bashTool},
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
	switch text {
	case ":status":
		status, err := session.Engine.Status(ctx, session.Agent)
		if err != nil {
			return err
		}
		fmt.Fprintf(session.Log, "%s (pending: %d)\n", status.State, status.Pending)
		if status.Failure != "" {
			fmt.Fprintln(session.Log, status.Failure)
		}
		return nil
	case ":stop":
		return session.Engine.Stop(ctx, session.Agent)
	case ":resume", ":start":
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
