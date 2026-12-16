package models

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The render model of failover chains. Both templates lay these out; the
// names, CEL and numbers are computed here.

// failoverCodes are the upstream statuses that evict a chain member and are
// retried on the next one. 400, 404, 413 and 422 describe the request, so
// they go back to the client.
var failoverCodes = []int{401, 402, 403, 408, 429, 500, 502, 503, 504, 529}

const (
	failoverEviction = "30s"
	failoverBackoff  = "200ms"
)

// FailoverModel is the concrete model of one failover step.
type FailoverModel struct {
	Step
	Transform Transform
}

// VirtualModel is a generated virtual model: a size guard (Conditional) or a
// failover group (Failover).
type VirtualModel struct {
	Name        string
	Conditional []ConditionalTarget
	Failover    []FailoverTarget
}

// ConditionalTarget is a conditional routing target; When "" always matches.
type ConditionalTarget struct{ When, Model string }

// FailoverTarget is a failover routing target; lower priorities are tried first.
type FailoverTarget struct {
	Model    string
	Priority int
}

// FailoverRetry is the global llm.policies.retry block.
type FailoverRetry struct {
	Attempts     int
	Backoff      string
	Codes        string // a YAML flow list body: "401, 402, ..."
	Precondition string // CEL: true only for requests routed to a chain
}

func (r *Resolved) chain(public string) *Chain {
	for i := range r.Failover {
		if r.Failover[i].Public == public {
			return &r.Failover[i]
		}
	}
	return nil
}

// Chained reports whether the route public (pinball-<name> or a passthrough
// name) has a failover chain.
func (r *Resolved) Chained(public string) bool { return r.chain(public) != nil }

// ModelName is the concrete model name of the route public: failover/<public>/0
// when it is chained (public is then a virtual model), else public itself.
func (r *Resolved) ModelName(public string) string {
	if r.Chained(public) {
		return member(public, 0)
	}
	return public
}

// member is the internal model name of member n of the route public: 0 is the
// primary, 1 to maxFailoverSteps the steps.
func member(public string, n int) string { return fmt.Sprintf("%s%s/%d", failoverPrefix, public, n) }

// overGroup is the failover group a size guard of the route public sends
// requests over n tokens to: the chain without the steps whose prompt_tokens
// is n or less.
func overGroup(public string, n int) string {
	return fmt.Sprintf("%s%s/over-%d", failoverPrefix, public, n)
}

// allGroup is the failover group of the whole chain behind a size guard.
func allGroup(public string) string { return failoverPrefix + public + "/all" }

// FailoverModels are the concrete step models of every chain, in chain order.
// Steps on the Pinball route get the tier transforms of the key's Pinball
// model; passthrough routes have no tier.
func (r *Resolved) FailoverModels() []FailoverModel {
	var out []FailoverModel
	for _, c := range r.Failover {
		for _, s := range c.Steps {
			out = append(out, FailoverModel{Step: s, Transform: r.transform(s.Provider, s.Model, c.Pinball && c.Tier == TierLight, c.Pinball)})
		}
	}
	return out
}

// FailoverVirtualModels are the virtual models of every chain. A chain without
// prompt_tokens limits is one failover group under the public name. With
// limits, the public name is a size guard: one branch per distinct limit,
// largest first, each to a group without the steps that limit excludes, and
// a last branch to the full chain.
func (r *Resolved) FailoverVirtualModels() []VirtualModel {
	var out []VirtualModel
	for _, c := range r.Failover {
		group := func(over int) []FailoverTarget {
			ts := []FailoverTarget{{Model: member(c.Public, 0), Priority: 0}}
			for i, s := range c.Steps {
				if s.PromptTokens == 0 || s.PromptTokens > over {
					ts = append(ts, FailoverTarget{Model: s.Name, Priority: i + 1})
				}
			}
			return ts
		}
		var limits []int
		for _, s := range c.Steps {
			if s.PromptTokens > 0 && !slices.Contains(limits, s.PromptTokens) {
				limits = append(limits, s.PromptTokens)
			}
		}
		if len(limits) == 0 {
			out = append(out, VirtualModel{Name: c.Public, Failover: group(0)})
			continue
		}
		slices.Sort(limits)
		slices.Reverse(limits)
		guard := VirtualModel{Name: c.Public}
		var groups []VirtualModel
		for _, n := range limits {
			ts := group(n)
			target := ts[0].Model // only the primary is left: no group needed
			if len(ts) > 1 {
				target = overGroup(c.Public, n)
				groups = append(groups, VirtualModel{Name: target, Failover: ts})
			}
			guard.Conditional = append(guard.Conditional, ConditionalTarget{When: fmt.Sprintf("size(request.body) * 2 / 7 > %d", n), Model: target})
		}
		all := allGroup(c.Public)
		guard.Conditional = append(guard.Conditional, ConditionalTarget{Model: all})
		out = append(out, guard)
		out = append(out, groups...)
		out = append(out, VirtualModel{Name: all, Failover: group(0)})
	}
	return out
}

// FailoverRetry is the retry policy, nil without chains. Retry is global in
// agentgateway, so the precondition limits it to requests that reach a chain:
// a chained public name (or a tier alias of one), or auto/pinball when
// Pinball's pick, or the fallback it leads to, is chained. The auto/pinball
// clauses mirror the auto routing in both templates: change them together.
func (r *Resolved) FailoverRetry() *FailoverRetry {
	if len(r.Failover) == 0 {
		return nil
	}
	attempts := 0
	var publics, keys []string
	for _, c := range r.Failover {
		attempts = max(attempts, len(c.Steps))
		publics = append(publics, c.Public)
		if c.Pinball {
			keys = append(keys, c.Key)
		}
	}
	for _, t := range []string{"light", "standard", "heavy"} {
		if m := r.TierModel(t); m != "" && r.Chained("pinball-"+m) {
			publics = append(publics, t)
		}
	}
	const model, pick = `json(request.body).model`, `default(extauthz.model, "")`
	routed := model + ` in ["auto", "pinball"]`
	clauses := []string{fmt.Sprintf("(%s in [%s])", model, celList(publics))}
	if len(keys) > 0 {
		clauses = append(clauses, fmt.Sprintf("(%s && %s in [%s])", routed, pick, celList(keys)))
	}
	if r.Fallback != "" && r.Chained("pinball-"+r.Fallback) {
		if r.discover {
			// a non-empty pick outside the pool goes to pinball-live
			clauses = append(clauses, fmt.Sprintf(`(%s && %s == "")`, routed, pick))
		} else {
			var pool []string
			for _, m := range r.Models {
				pool = append(pool, m.PinballName)
			}
			clauses = append(clauses, fmt.Sprintf("(%s && !(%s in [%s]))", routed, pick, celList(pool)))
		}
	}
	return &FailoverRetry{Attempts: attempts, Backoff: failoverBackoff, Codes: intList(failoverCodes), Precondition: strings.Join(clauses, " || ")}
}

// FailoverUnhealthyCEL marks a chain member unhealthy on no response at all
// (refused, timed out, DNS) or on a failoverCodes status.
func (r *Resolved) FailoverUnhealthyCEL() string {
	return fmt.Sprintf("default(response.code, 0) == 0 || response.code in [%s]", intList(failoverCodes))
}

// FailoverEviction is how long an unhealthy member is skipped (agentgateway
// multiplies it by the consecutive evictions).
func (r *Resolved) FailoverEviction() string { return failoverEviction }

func celList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = strconv.Quote(n)
	}
	return strings.Join(q, ", ")
}

func intList(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, ", ")
}
