package models

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jeefy/convergence/internal/config"
)

// Failover is the `failover:` block of models.yaml: per model name, the steps
// agentgateway falls through to, in order, when the model's provider fails.
type Failover map[string][]Step

// Step is one failover step: an upstream checked like a passthrough entry
// (never auth: oauth) plus an optional prompt size limit.
type Step struct {
	Passthrough
	// PromptTokens skips the step when the request's estimated prompt size
	// (3.5 characters per token over the whole body) is larger. 0 = no limit.
	PromptTokens int
}

// stepEntry is a failover step as written in models.yaml: the passthrough
// fields plus prompt_tokens. Its auth is decoded only so that ParseFailover
// can reject it by name.
type stepEntry struct {
	passthroughEntry `yaml:",inline"`
	PromptTokens     *int `yaml:"prompt_tokens"`
}

const (
	maxFailoverSteps = 3
	// failoverPrefix starts every generated internal model name, so user model
	// names (passthrough, pinball.models, images) may not use it.
	failoverPrefix = "failover/"
)

// ParseFailover extracts the `failover:` block (strict). Nil when absent.
// Keys are checked against the resolved models by ApplyFailover.
func ParseFailover(data []byte) (Failover, error) {
	var f struct {
		Failover yaml.Node `yaml:"failover"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parsing models.yaml: %w", err)
	}
	if f.Failover.IsZero() || f.Failover.ShortTag() == "!!null" {
		return nil, nil // absent, or every chain commented out
	}
	// Pointers keep a "-" with no step after it (or a commented-out step) as
	// nil; yaml.v3 drops such items from a []stepEntry, shifting the indexes.
	var m map[string][]*stepEntry
	b, err := yaml.Marshal(&f.Failover)
	if err != nil {
		return nil, fmt.Errorf("models.yaml: failover: %w", err)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		if strings.Contains(err.Error(), "unknown anchor") {
			return nil, fmt.Errorf("models.yaml: failover: %w (anchors used inside failover: must be defined inside it)", err)
		}
		return nil, fmt.Errorf("models.yaml: failover: %w", err)
	}
	out := Failover{}
	for _, key := range slices.Sorted(maps.Keys(m)) {
		entries := m[key]
		if len(entries) == 0 || len(entries) > maxFailoverSteps {
			return nil, fmt.Errorf("models.yaml: failover.%s: needs 1 to %d steps, got %d", key, maxFailoverSteps, len(entries))
		}
		steps := make([]Step, 0, len(entries))
		for i, e := range entries {
			where := fmt.Sprintf("failover.%s[%d]", key, i)
			if e == nil {
				return nil, fmt.Errorf("models.yaml: %s: empty step (~, or a \"-\" with nothing after it)", where)
			}
			if e.Auth != "" {
				return nil, fmt.Errorf("models.yaml: %s: auth is not supported on failover steps (subscription tokens never serve fall-through traffic)", where)
			}
			p, err := checkEntry(where, e.passthroughEntry)
			if err != nil {
				return nil, err
			}
			// The rendered agentgateway.yaml is world-readable (0644);
			// checkEntry has parsed base_url already.
			if u, _ := url.Parse(p.BaseURL); u != nil && u.User != nil {
				return nil, fmt.Errorf("models.yaml: %s: base_url must not contain credentials (put the key in the env var api_key_env names)", where)
			}
			s := Step{Passthrough: p}
			if e.PromptTokens != nil {
				if *e.PromptTokens <= 0 {
					return nil, fmt.Errorf("models.yaml: %s: prompt_tokens must be greater than 0", where)
				}
				s.PromptTokens = *e.PromptTokens
			}
			steps = append(steps, s)
		}
		out[key] = steps
	}
	return out, nil
}

// Chain is the failover chain of one route: the public model name the route
// already uses becomes a virtual model over its primary and the steps.
type Chain struct {
	Public  string // pinball-<Key> on the Pinball route, <Key> on the passthrough route
	Key     string // the failover: key
	Pinball bool   // the Pinball route
	Tier    Tier   // tier of the Pinball model (Pinball route only)
	// Steps have Name set to their internal model name (failover/<Public>/<n>)
	// and Endpoint to their provider block.
	Steps []Step
}

// ApplyFailover resolves f against r's models. A key names a Pinball model, a
// passthrough or both, and every route it names gets a chain. ollamaURL is the
// base_url of ollama steps that set none ("" on a cluster, where they need
// one); discover is config discover_models (Pinball picks outside the pool go
// to pinball-live, which has no chain).
func (r *Resolved) ApplyFailover(f Failover, ollamaURL string, discover bool) error {
	r.discover = discover
	tiers := map[string]Tier{}
	for _, m := range r.Models {
		tiers[m.PinballName] = m.Tier
	}
	pass := map[string]Passthrough{}
	seen := endpoints{}
	oauthKeys := map[string]bool{}
	for _, p := range r.Passthrough {
		pass[p.Name] = p
		if p.Endpoint != "" {
			seen[p.endpointKey()] = p.Endpoint
		}
		if p.Auth == AuthOAuth {
			oauthKeys[p.KeyEnv] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(f)) {
		tier, inPool := tiers[key]
		p, isPass := pass[key]
		if !inPool && !isPass {
			return fmt.Errorf("models.yaml: failover.%s: not a Pinball model or passthrough name", key)
		}
		if isPass && p.Auth == AuthOAuth {
			return fmt.Errorf("models.yaml: failover.%s: an auth: oauth passthrough can't have a failover chain (subscription tokens never serve fall-through traffic)", key)
		}
		steps := make([]Step, len(f[key]))
		for i, s := range f[key] {
			if s.Provider == UpstreamOllama {
				// Completions-only, so Messages requests are translated to chat
				// completions rather than the Responses API.
				s.Completions = true
				if s.BaseURL == "" {
					s.BaseURL = ollamaURL
				}
				if s.BaseURL == "" {
					return fmt.Errorf("models.yaml: failover.%s[%d]: provider ollama needs base_url", key, i)
				}
			}
			// copilot-api, which serves the copilot provider, runs only under
			// provider copilot.
			if s.Provider == UpstreamCopilot && r.Provider != config.ProviderCopilot {
				return fmt.Errorf("models.yaml: failover.%s[%d]: provider copilot is only available when provider is copilot", key, i)
			}
			// A step with neither base_url nor api_key_env uses the shared
			// anthropic or openai provider, so it needs provider direct:
			// locally only direct passes ANTHROPIC_API_KEY and OPENAI_API_KEY
			// to the gateway, which exits on an unset variable. A cluster
			// renders the --anthropic-key and --openai-key values instead:
			// under direct the installer requires them for such a step, and
			// a reinstall without those flags does not reuse them.
			if (s.Provider == UpstreamAnthropic || s.Provider == UpstreamOpenAI) && s.BaseURL == "" && s.KeyEnv == "" && r.Provider != config.ProviderDirect {
				return fmt.Errorf("models.yaml: failover.%s[%d]: provider %s needs api_key_env unless provider is direct", key, i, s.Provider)
			}
			if oauthKeys[s.KeyEnv] {
				return fmt.Errorf("models.yaml: failover.%s[%d]: api_key_env %s is an auth: oauth passthrough's token (subscription tokens never serve fall-through traffic)", key, i, s.KeyEnv)
			}
			if s.BaseURL != "" || s.KeyEnv != "" {
				s.Endpoint = seen.name(s.Passthrough)
			}
			steps[i] = s
		}
		if inPool {
			r.Failover = append(r.Failover, newChain("pinball-"+key, key, true, tier, steps))
		}
		if isPass {
			r.Failover = append(r.Failover, newChain(key, key, false, "", steps))
		}
	}
	return nil
}

func newChain(public, key string, pinball bool, tier Tier, steps []Step) Chain {
	c := Chain{Public: public, Key: key, Pinball: pinball, Tier: tier, Steps: make([]Step, len(steps))}
	for i, s := range steps {
		s.Name = member(public, i+1)
		c.Steps[i] = s
	}
	return c
}

// allEntries are the passthrough entries plus every failover step: all the
// non-pool models that need a provider block, a key or a price.
func (r *Resolved) allEntries() []Passthrough {
	out := append([]Passthrough(nil), r.Passthrough...)
	for _, c := range r.Failover {
		for _, s := range c.Steps {
			out = append(out, s.Passthrough)
		}
	}
	return out
}
