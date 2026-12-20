package apphost

import (
	"fmt"
	"strings"
	"time"

	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

type InferenceOptions struct {
	URL, TokenEnv, CAFile string
}

// withInference pins every profile to a single trusted gateway. The same
// settings and factories are used for model turns and both compact phases.
func withInference(settings cliconfig.Config, opt InferenceOptions) (cliconfig.Config, ClientFactories, func(), error) {
	u, err := servicehttp.HTTPS(opt.URL)
	if err != nil || strings.TrimRight(u.Path, "/") != "/v1" || (u.RawPath != "" && u.RawPath != u.Path) {
		return settings, ClientFactories{}, nil, fmt.Errorf("inference URL must be HTTPS with path /v1 and no credentials, query or fragment")
	}
	if opt.TokenEnv == "" {
		opt.TokenEnv = "ZEROLOOP_INFERENCE_TOKEN"
	}
	token, err := servicehttp.Token(opt.TokenEnv)
	if err != nil {
		return settings, ClientFactories{}, nil, err
	}
	httpClient, err := servicehttp.Client(4*time.Minute, opt.CAFile)
	if err != nil {
		return settings, ClientFactories{}, nil, err
	}
	u.Path, u.RawPath = "/v1/", ""
	client := openai.NewClient(option.WithBaseURL(u.String()), option.WithAPIKey(token),
		option.WithHTTPClient(httpClient), option.WithMaxRetries(0))
	settings.DefaultLLM = settings.ResolveDefaultLLMID()
	settings.LLMs = settings.Profiles()
	for i := range settings.LLMs {
		settings.LLMs[i].BaseURL, settings.LLMs[i].APIKeyEnv = u.String(), opt.TokenEnv
	}
	return settings, ClientFactories{
		Responses: func(cliconfig.Responses) (openairesponses.Client, error) { return &client.Responses, nil },
		Chat:      func(cliconfig.Chat) (chatcompletions.Client, error) { return &client.Chat.Completions, nil },
	}, httpClient.CloseIdleConnections, nil
}
