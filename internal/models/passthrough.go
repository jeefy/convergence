package models

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Passthrough is one entry of the `passthrough:` block of models.yaml: a fixed
// client-visible model name served by one upstream, without Pinball routing.
// (The block cannot be called `direct:`: that is the provider override key.)
type Passthrough struct {
	Name     string
	Provider string // UpstreamCopilot | UpstreamOpenAI | UpstreamAnthropic | UpstreamOllama | UpstreamOpenRouter
	Model    string
	// BaseURL/KeyEnv are optional: a custom endpoint (e.g. Ollama Cloud) and the
	// NAME of the env var holding its API key (never the key itself).
	BaseURL string
	KeyEnv  string
	// Auth is "" (provider default, x-api-key) or "oauth" (anthropic only: the key is a Claude
	// subscription token sent as Authorization: Bearer with the oauth beta header).
	Auth string
	// Endpoint is the agentgateway provider name of a custom endpoint ("" = shared family provider).
	Endpoint string
	// Completions renders the endpoint as a completions-only custom provider
	// (ollama failover steps; see CompletionsPath).
	Completions bool
}

// endpointKey identifies one custom endpoint provider block.
type endpointKey struct {
	provider, baseURL, keyEnv, auth string
	completions                     bool
}

func (p Passthrough) endpointKey() endpointKey {
	return endpointKey{p.Provider, p.BaseURL, p.KeyEnv, p.Auth, p.Completions}
}

// endpoints numbers the custom endpoint provider blocks: one per distinct
// endpointKey, named <provider>-ep<n>, where n counts all blocks (not each
// provider's) in the order they are first used. ApplyFailover seeds it with
// ParsePassthrough's names, which are ep1 to ep<len>, so the next number is
// always free.
type endpoints map[endpointKey]string

// name returns the provider block of p's endpoint, numbering a new one the
// first time the endpoint is seen.
func (e endpoints) name(p Passthrough) string {
	k := p.endpointKey()
	if e[k] == "" {
		e[k] = fmt.Sprintf("%s-ep%d", p.Provider, len(e)+1)
	}
	return e[k]
}

// CompletionsPath is the format path of a completions-only endpoint: a custom
// provider appends /chat/completions to the base_url path, so a base_url with
// no path needs the full path. "" when base_url has a path (for example /v1).
func (p Passthrough) CompletionsPath() string {
	if u, err := url.Parse(p.BaseURL); err == nil && (u.Path == "" || u.Path == "/") {
		return "/v1/chat/completions"
	}
	return ""
}

// passthroughEntry is a passthrough entry as written in models.yaml. Failover
// steps decode it inline too (stepEntry), so a field added here is also a step
// field: ParseFailover must reject by name any field that fall-through traffic
// must not use, as it does auth.
type passthroughEntry struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
	BaseURL  string `yaml:"base_url"`
	KeyEnv   string `yaml:"api_key_env"`
	Auth     string `yaml:"auth"`
}

// AuthOAuth marks a Claude subscription token (from `claude setup-token`).
const AuthOAuth = "oauth"

// modelName keeps passthrough names safe to render unquoted in YAML and inside CEL strings.
var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*$`)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// reservedEnv are env vars convergence itself writes to .env / the gateway.
var reservedEnv = map[string]bool{"STANDIN_SALT": true, "GH_TOKEN": true, "OPENAI_API_KEY": true, "ANTHROPIC_API_KEY": true}

// reserved are the virtual model names passthrough entries must not shadow.
var reserved = map[string]bool{"auto": true, "pinball": true, "light": true, "standard": true, "heavy": true}

// ParsePassthrough extracts the `passthrough:` block (strict). Nil when absent.
func ParsePassthrough(data []byte) ([]Passthrough, error) {
	var f struct {
		Passthrough yaml.Node `yaml:"passthrough"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parsing models.yaml: %w", err)
	}
	if f.Passthrough.IsZero() {
		return nil, nil
	}
	var m map[string]passthroughEntry
	b, _ := yaml.Marshal(&f.Passthrough)
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("models.yaml: passthrough: %w", err)
	}
	var out []Passthrough
	for name, e := range m {
		if !modelName.MatchString(name) {
			return nil, fmt.Errorf("models.yaml: passthrough: name %q may only contain letters, digits and . _ : / -", name)
		}
		if reserved[name] || strings.HasPrefix(name, "pinball-") {
			return nil, fmt.Errorf("models.yaml: passthrough: name %q collides with a pinball model name", name)
		}
		if strings.HasPrefix(name, failoverPrefix) {
			return nil, fmt.Errorf("models.yaml: passthrough: name %q uses the reserved %s prefix", name, failoverPrefix)
		}
		p, err := checkEntry("passthrough."+name, e)
		if err != nil {
			return nil, err
		}
		p.Name = name
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	// One provider per distinct (provider, base_url, api_key_env, auth).
	seen := endpoints{}
	for i := range out {
		p := &out[i]
		if p.BaseURL == "" && p.KeyEnv == "" {
			continue
		}
		p.Endpoint = seen.name(*p)
	}
	return out, nil
}

// checkEntry validates one upstream entry (a passthrough entry or a failover
// step); where names it in errors, e.g. "passthrough.glm-5.2".
func checkEntry(where string, e passthroughEntry) (Passthrough, error) {
	switch e.Provider {
	case UpstreamCopilot, UpstreamOpenAI, UpstreamAnthropic, UpstreamOllama, UpstreamOpenRouter:
	default:
		return Passthrough{}, fmt.Errorf("models.yaml: %s: unknown provider %q (want copilot, openai, anthropic, ollama or openrouter)", where, e.Provider)
	}
	if strings.TrimSpace(e.Model) == "" {
		return Passthrough{}, fmt.Errorf("models.yaml: %s: empty model", where)
	}
	p := Passthrough{Provider: e.Provider, Model: strings.TrimSpace(e.Model), BaseURL: strings.TrimSpace(e.BaseURL), KeyEnv: strings.TrimSpace(e.KeyEnv), Auth: strings.TrimSpace(e.Auth)}
	switch p.Auth {
	case "":
	case AuthOAuth:
		if p.Provider != UpstreamAnthropic || p.KeyEnv == "" {
			return Passthrough{}, fmt.Errorf("models.yaml: %s: auth: oauth needs provider anthropic and api_key_env", where)
		}
		if p.KeyEnv == OpenRouterKeyEnv {
			// openrouter-direct would send the subscription token to OpenRouter.
			return Passthrough{}, fmt.Errorf("models.yaml: %s: auth: oauth needs its own api_key_env, not %s (the shared OpenRouter provider reads it)", where, OpenRouterKeyEnv)
		}
	default:
		return Passthrough{}, fmt.Errorf("models.yaml: %s: unknown auth %q (want oauth)", where, p.Auth)
	}
	if p.BaseURL != "" {
		if u, err := url.Parse(p.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Passthrough{}, fmt.Errorf("models.yaml: %s: base_url %q must be an http(s) URL", where, p.BaseURL)
		}
	}
	if p.KeyEnv != "" && (!envName.MatchString(p.KeyEnv) || reservedEnv[p.KeyEnv]) {
		// The value is left out: it can be a pasted key.
		return Passthrough{}, fmt.Errorf("models.yaml: %s: api_key_env must be an env var NAME (not the key) and not one of STANDIN_SALT, GH_TOKEN, OPENAI_API_KEY, ANTHROPIC_API_KEY", where)
	}
	if (p.BaseURL != "" || p.KeyEnv != "") && p.Provider == UpstreamCopilot {
		return Passthrough{}, fmt.Errorf("models.yaml: %s: base_url/api_key_env are not supported for provider copilot", where)
	}
	if p.Provider == UpstreamOpenRouter && p.BaseURL != "" && p.KeyEnv == "" {
		p.KeyEnv = OpenRouterKeyEnv // a custom OpenRouter base URL still needs the key
	}
	return p, nil
}

// Endpoints returns one passthrough per distinct custom endpoint (provider block to render).
func Endpoints(ps []Passthrough) []Passthrough {
	var out []Passthrough
	seen := map[string]bool{}
	for _, p := range ps {
		if p.Endpoint != "" && !seen[p.Endpoint] {
			seen[p.Endpoint] = true
			out = append(out, p)
		}
	}
	return out
}

// KeyEnvs returns the sorted distinct api_key_env names.
func KeyEnvs(ps []Passthrough) []string {
	set := map[string]bool{}
	for _, p := range ps {
		if p.KeyEnv != "" {
			set[p.KeyEnv] = true
		}
	}
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Ref is the agentgateway provider name serving p; shared is the family provider name.
func (p Passthrough) Ref(shared string) string {
	if p.Endpoint != "" {
		return p.Endpoint
	}
	return shared
}
