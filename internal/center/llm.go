package center

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/llmcatalog"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

type profileVault struct {
	catalog llmcatalog.Catalog
	box     cipher.AEAD
}

func loadProfiles() (*profileVault, error) {
	catalog, err := llmcatalog.Load(os.Getenv("ZEROLOOP_LLM_CATALOG"))
	if err != nil || catalog == nil {
		return nil, err
	}
	path := os.Getenv("ZEROLOOP_LLM_KEY_FILE")
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() != 32 {
		return nil, errors.New("LLM profiles require a private 32-byte ZEROLOOP_LLM_KEY_FILE")
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &profileVault{catalog, box}, nil
}
func (v *profileVault) endpoint(p sp.LLMProfile) string {
	if v == nil || !p.ValidRoute() {
		return ""
	}
	if p.BaseURL != "" {
		if p.Preset != "" && !v.catalog.MatchesPreset(p.Preset, p.BaseURL, p.WireAPI) {
			return ""
		}
		return p.BaseURL
	}
	return v.catalog[p.CatalogKey()].BaseURL
}

func (v *profileVault) aad(owner centerpolicy.Subject, p sp.LLMProfile) []byte {
	fields := []string{"zeroloop-llm-v1", owner.Issuer, owner.ID, p.ID, p.Model, v.endpoint(p)}
	// Keep existing catalog ciphertext readable. A custom binding also
	// authenticates its API format or preset, even at the same URL.
	if p.WireAPI != "" || p.Preset != "" {
		fields = append(fields, p.WireAPI, p.Preset)
	}
	if p.ModelSettings != (sp.ModelSettings{}) {
		settings, _ := json.Marshal(p.ModelSettings)
		fields = append(fields, string(settings))
	}
	b, _ := json.Marshal(fields)
	return b
}
func (v *profileVault) web(web *centeroidc.Web, st *storeclient.Client, origin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if v == nil {
			if r.Method != http.MethodGet {
				http.Error(w, "LLM profiles disabled", 503)
				return
			}
			chatWriteJSON(w, map[string]any{"enabled": false, "models": []string{}, "profiles": []sp.LLMProfile{}})
			return
		}
		q := sp.ProfileQuery{Owner: owner}
		if r.Method == http.MethodDelete {
			if !validJobCommand(w, r, origin) {
				return
			}
			q.Delete = r.PathValue("profile")
			if !chatID.MatchString(q.Delete) {
				http.Error(w, "invalid profile", 400)
				return
			}
		}
		if r.Method == http.MethodPut {
			if origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "forbidden", 403)
				return
			}
			var in struct {
				sp.LLMProfile
				APIKey string `json:"api_key"`
			}
			if servicehttp.Decode(r.Body, 8192, &in) != nil {
				http.Error(w, "invalid profile", 400)
				return
			}
			in.Model = strings.TrimSpace(in.Model)
			in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
			if in.Preset == in.Model && in.BaseURL == "" {
				in.Preset = ""
			}
			if !chatID.MatchString(in.ID) || v.endpoint(in.LLMProfile) == "" || len(in.APIKey) < 1 || len(in.APIKey) > 3072 || strings.IndexFunc(in.APIKey, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
				http.Error(w, "invalid profile", 400)
				return
			}
			q.Save = &sp.StoredProfile{LLMProfile: in.LLMProfile, Sealed: v.box.Seal(nil, nil, []byte(in.APIKey), v.aad(owner, in.LLMProfile))}
		}
		out, err := st.Profiles(r.Context(), q)
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		if ref := out.InUse; ref != nil {
			http.Error(w, "Profile in use by "+ref.WorkspaceID+"/"+ref.AgentID+". Rebind all agents first, including archived agents.", 409)
			return
		}
		models := make([]string, 0, len(v.catalog))
		for m := range v.catalog {
			models = append(models, m)
		}
		slices.Sort(models)
		templates := make([]sp.LLMProfile, 0, len(models))
		for _, id := range models {
			templates = append(templates, v.catalog[id].Template())
		}
		chatWriteJSON(w, map[string]any{"enabled": true, "models": models, "templates": templates, "profiles": out.Profiles})
	}
}
func (v *profileVault) resolve(out sp.ProfileResult) (sp.ModelBinding, error) {
	if out.Selected == nil {
		return sp.ModelBinding{Legacy: true}, nil
	}
	p := out.Selected
	endpoint := v.endpoint(p.LLMProfile)
	if endpoint == "" {
		return sp.ModelBinding{}, errors.New("model unavailable")
	}
	key, err := v.box.Open(nil, nil, p.Sealed, v.aad(out.Owner, p.LLMProfile))
	if err != nil {
		return sp.ModelBinding{}, err
	}
	defer clear(key)
	return sp.ModelBinding{BindingVersion: out.BindingVersion, ModelSettings: p.ModelSettings, Model: p.Model, BaseURL: endpoint, WireAPI: p.WireAPI, Preset: p.Preset, APIKey: string(key)}, nil
}
func (v *profileVault) worker(id *centeridentity.Authenticator, st *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil {
			http.Error(w, "HTTPS required", 400)
			return
		}
		p, err := id.Verify(r.Context(), *r.TLS)
		if err != nil || p.Node().Role != centeridentity.Worker {
			http.Error(w, "not admitted", 403)
			return
		}
		var ref sp.ChatRef
		if servicehttp.Decode(r.Body, 4096, &ref) != nil {
			http.Error(w, "invalid agent", 400)
			return
		}
		out, err := st.Profiles(r.Context(), sp.ProfileQuery{Worker: p.Node().ID, Ref: ref})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		b, err := v.resolve(out)
		if err != nil {
			http.Error(w, "LLM profile unavailable", 503)
			return
		}
		b.CanMessageParent = out.CanMessageParent
		bindSystemSkill(&b, out.Agent)
		chatWriteJSON(w, b)
	}
}

func (v *profileVault) editAgent(web *centeroidc.Web, st *storeclient.Client, broker *agentStateBroker, origin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		if v == nil {
			http.Error(w, "LLM profiles disabled", 503)
			return
		}
		if origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "forbidden", 403)
			return
		}
		ref := sp.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
		var in struct {
			ChildProfile     *string `json:"child_profile_id"`
			ShareExecutors   bool    `json:"share_executors"`
			Name             string  `json:"name"`
			PreviousName     string  `json:"previous_name"`
			Version          *uint64 `json:"binding_version"`
			ProfileID        string  `json:"llm_profile_id"`
			ExpectedEndpoint string  `json:"expected_endpoint,omitempty"`
			ExpectedModel    string  `json:"expected_model,omitempty"`
		}
		if servicehttp.Decode(r.Body, 2048, &in) != nil || !chatID.MatchString(ref.WorkspaceID) || !chatID.MatchString(ref.AgentID) || !chatID.MatchString(in.ProfileID) || !chatName.MatchString(in.Name) || in.Version == nil || in.PreviousName == "" {
			http.Error(w, "invalid agent settings", 400)
			return
		}
		list, err := st.Profiles(r.Context(), sp.ProfileQuery{Owner: owner})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		if in.ChildProfile != nil && !v.childAvailable(list.Profiles, *in.ChildProfile) {
			http.Error(w, "Invalid child profile", 400)
			return
		}
		for _, p := range list.Profiles {
			if p.ID != in.ProfileID {
				continue
			}
			endpoint := v.endpoint(p)
			if (in.ExpectedEndpoint != "" && in.ExpectedEndpoint != endpoint) || (in.ExpectedModel != "" && in.ExpectedModel != p.Model) {
				http.Error(w, "Profile changed. Reopen the editor to verify the new destination.", 409)
				return
			}
			if endpoint == "" {
				http.Error(w, "Profile unavailable. Choose another profile.", 409)
				return
			}
			edit := sp.AgentEdit{ChildProfile: in.ChildProfile, ShareExecutors: in.ShareExecutors, Name: in.Name, PreviousName: in.PreviousName, BindingVersion: *in.Version, Target: p}
			out, err := st.Profiles(r.Context(), sp.ProfileQuery{Owner: owner, Ref: ref, Edit: &edit})
			if errors.Is(err, sp.ErrConflict) {
				http.Error(w, "Agent or profile changed. Reload and try again.", 409)
				return
			}
			if err != nil {
				chatWriteStoreErr(w, err)
				return
			}
			broker.catalog(owner, ref.WorkspaceID)
			chatWriteJSON(w, out.Agent)
			return
		}
		http.NotFound(w, r)
	}
}
