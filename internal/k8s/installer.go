package k8s

import (
	"bytes"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/jeefy/convergence/internal/config"
	"github.com/jeefy/convergence/internal/models"
	"github.com/jeefy/convergence/internal/prompts"
)

//go:embed assets/*
var k8sAssets embed.FS

type ClusterOptions struct {
	Namespace    string
	Provider     string
	CopilotToken string
	OpenAIKey    string
	AnthropicKey string
	StandinSalt  string
	OptimizerDSN string // when set, renders the optimizer CronJob + overlay PVC
	OptSchedule  string
	FailOpen     bool             // Stand-In ext_proc failureMode: failOpen (UNSCRUBBED passthrough) vs failClosed
	OTel         config.OTel      // optional OTLP trace export
	SystemPrompt prompts.Settings // optional system prompt (request transformation on each model)
	// DiscoverModels points Pinball at copilot-api's /v1/models (provider copilot only).
	DiscoverModels bool
	// RequestLogDB is an external Postgres DSN; RequestLogPostgres renders one in-cluster.
	// Either enables agentgateway's request log (llm: full) and the optimizer CronJob.
	RequestLogDB         string
	RequestLogPostgres   bool
	RequestLogPGPassword string // generated when empty; reuse the existing one on re-install (PVC keeps the old one)
	RequestLogPGSize     string
	// RequestLogRetention (Go duration, empty = keep forever) renders a daily CronJob deleting older request_logs.
	RequestLogRetention string
	RetentionSeconds    int64  // derived from RequestLogRetention
	OpenAIBaseURL       string // testing/self-hosted OpenAI-compatible endpoint for provider=direct
	StandinPatternsFile string // optional patterns.yaml; rendered into ConfigMap stand-in-patterns (replaces the image default)
	ModelsFile          string // optional models.yaml override (same schema as ~/.convergence/models.yaml)
	IngressHost         string // when set, renders an Ingress resource pointing to agentgateway:3000
	EnablePDB           bool   // when true, renders PodDisruptionBudgets (minAvailable: 1) for gateway, stand-in, and pinball
	// ServiceMonitor renders prometheus-operator ServiceMonitors for the
	// gateway, Stand-In and Pinball metrics ports plus a NetworkPolicy that
	// lets pods in MonitoringNamespace scrape them. ServiceMonitorLabels
	// ("key=value") must match the Prometheus serviceMonitorSelector.
	ServiceMonitor       bool
	ServiceMonitorLabels []string
	MonitoringNamespace  string
	PassthroughSecret    string // existing Secret holding the PassthroughKeys
	// PassthroughKeys is set by a RenderManifests call that succeeds: the
	// PassthroughSecret keys the rendered gateway reads (passthrough,
	// OpenRouter and failover step keys).
	PassthroughKeys []string
	DryRun          bool

	ImageAgentGateway string
	ImageStandIn      string
	// ExtProcTimeout overrides the ext_proc requestTimeout (default 5s).
	ExtProcTimeout  string
	ImagePinball    string
	ImageCopilotAPI string
	// StandinCPURequest/Limit override Stand-In's CPU (defaults 50m/500m).
	StandinCPURequest string
	StandinCPULimit   string
}

// RequestLogEnabled reports whether agentgateway writes the Postgres request log.
func (o *ClusterOptions) RequestLogEnabled() bool { return o.RequestLogDB != "" }

const minRetention = 24 * time.Hour

// RenderManifests renders the install manifests for opts. It fills defaults
// into opts (among them RequestLogDB from RequestLogPostgres) and sets
// PassthroughKeys, so render a ClusterOptions value once: a second render
// with RequestLogPostgres fails as mutually exclusive with the RequestLogDB
// the first one set.
func RenderManifests(opts *ClusterOptions) (string, error) {
	if err := opts.OTel.Validate(); err != nil {
		return "", err
	}
	if err := opts.SystemPrompt.Validate(); err != nil {
		return "", err
	}
	if err := config.ValidateExtProcTimeout(opts.ExtProcTimeout); err != nil {
		return "", err
	}
	for _, q := range []string{opts.StandinCPURequest, opts.StandinCPULimit} {
		if q != "" && !cpuQuantity.MatchString(q) {
			return "", fmt.Errorf("invalid stand-in CPU quantity %q (want e.g. 200m or 2)", q)
		}
	}
	if opts.ServiceMonitor {
		if len(opts.ServiceMonitorLabels) == 0 {
			opts.ServiceMonitorLabels = []string{"release=prometheus-operator"}
		}
		for _, l := range opts.ServiceMonitorLabels {
			if !labelPair.MatchString(l) {
				return "", fmt.Errorf("invalid --service-monitor-label %q (want key=value)", l)
			}
		}
		if opts.MonitoringNamespace == "" {
			opts.MonitoringNamespace = "monitoring"
		}
	}
	switch opts.Provider {
	case "copilot", "direct":
	default:
		return "", fmt.Errorf("unsupported provider %q: must be copilot or direct", opts.Provider)
	}
	tmplData, err := k8sAssets.ReadFile("assets/manifests.yaml.tmpl")
	if err != nil {
		return "", fmt.Errorf("reading k8s template: %w", err)
	}

	if opts.StandinSalt == "" {
		opts.StandinSalt, _ = config.GenerateSalt()
	}
	if opts.PassthroughSecret == "" {
		opts.PassthroughSecret = "convergence-passthrough"
	}
	if opts.DiscoverModels && opts.Provider != "copilot" {
		return "", fmt.Errorf("--discover-models needs --provider copilot: direct has no single model list for pinball")
	}
	if opts.RequestLogDB != "" && opts.RequestLogPostgres {
		return "", fmt.Errorf("--request-log-db and --request-log-postgres are mutually exclusive")
	}
	if opts.RequestLogRetention != "" {
		d, err := time.ParseDuration(opts.RequestLogRetention)
		if err != nil {
			return "", fmt.Errorf("invalid --request-log-retention %q: %w (use a Go duration such as 720h)", opts.RequestLogRetention, err)
		}
		// The optimizer samples the last day (pinball-optimize --days default 1).
		if d < minRetention {
			return "", fmt.Errorf("--request-log-retention %q is shorter than the optimizer's 24h sampling window", opts.RequestLogRetention)
		}
		if opts.RequestLogDB == "" && !opts.RequestLogPostgres {
			return "", fmt.Errorf("--request-log-retention needs --request-log-postgres or --request-log-db")
		}
		opts.RetentionSeconds = int64(d.Seconds())
	}
	if opts.RequestLogPostgres {
		if opts.RequestLogPGPassword == "" {
			opts.RequestLogPGPassword, _ = config.GenerateSalt()
		}
		if opts.RequestLogPGSize == "" {
			opts.RequestLogPGSize = "5Gi"
		}
		opts.RequestLogDB = fmt.Sprintf("postgres://convergence:%s@request-log-postgres.%s.svc.cluster.local:5432/agentgateway?sslmode=disable", opts.RequestLogPGPassword, opts.Namespace)
	}
	if opts.RequestLogDB != "" {
		opts.OptimizerDSN = opts.RequestLogDB
	}
	if opts.OptSchedule == "" {
		opts.OptSchedule = "0 3 * * 0" // weekly Sunday 03:00
	}

	var override *models.Overrides
	var pinball *models.Pinball
	var passthrough []models.Passthrough
	var modelsRaw []byte
	if opts.ModelsFile != "" {
		raw, err := os.ReadFile(opts.ModelsFile)
		if err != nil {
			return "", fmt.Errorf("reading models file: %w", err)
		}
		o, err := models.ParseOverrides(raw)
		if err != nil {
			return "", err
		}
		override = &o
		modelsRaw = raw
		if pinball, err = models.ParsePinball(raw); err != nil {
			return "", err
		}
		if passthrough, err = models.ParsePassthrough(raw); err != nil {
			return "", err
		}
	}
	res, err := models.Resolve(config.ProviderType(opts.Provider), override)
	if err != nil {
		return "", err
	}
	res.Passthrough = passthrough
	if res.Images, err = models.ParseImages(modelsRaw); err != nil {
		return "", err
	}
	if len(res.Images) > 0 && opts.Provider != "copilot" {
		return "", fmt.Errorf("models.yaml: images needs --provider copilot")
	}
	for _, p := range passthrough {
		if !availableOnCluster(p.Provider, p.BaseURL, opts.Provider) {
			return "", fmt.Errorf("models.yaml: passthrough.%s: provider %s is not available on this cluster install", p.Name, p.Provider)
		}
	}
	if err := res.ApplyPinball(pinball); err != nil {
		return "", err
	}
	for _, m := range res.Models {
		// Pool models have no base_url, so an ollama one is always rejected.
		if !availableOnCluster(m.UpstreamProvider, "", opts.Provider) {
			return "", fmt.Errorf("models.yaml: pinball model %s: provider %s is not available on this cluster install", m.PinballName, m.UpstreamProvider)
		}
	}
	failover, err := models.ParseFailover(modelsRaw)
	if err != nil {
		return "", err
	}
	for _, k := range slices.Sorted(maps.Keys(failover)) {
		for i, s := range failover[k] {
			if !availableOnCluster(s.Provider, s.BaseURL, opts.Provider) {
				return "", fmt.Errorf("models.yaml: failover.%s[%d]: provider %s is not available on this cluster install", k, i, s.Provider)
			}
			// A step with neither base_url nor api_key_env uses the direct
			// provider, whose key is the flag value: without it the step would
			// render an empty key and fail every request. The hidden test flag
			// --openai-base-url also passes, so the message leaves it out.
			if opts.Provider == "direct" && s.BaseURL == "" && s.KeyEnv == "" {
				if s.Provider == models.UpstreamAnthropic && opts.AnthropicKey == "" {
					return "", fmt.Errorf("models.yaml: failover.%s[%d]: provider anthropic needs api_key_env or --anthropic-key", k, i)
				}
				if s.Provider == models.UpstreamOpenAI && opts.OpenAIKey == "" && opts.OpenAIBaseURL == "" {
					return "", fmt.Errorf("models.yaml: failover.%s[%d]: provider openai needs api_key_env or --openai-key", k, i)
				}
			}
		}
	}
	if err := res.ApplyFailover(failover, "", opts.DiscoverModels); err != nil {
		return "", err
	}
	data := newTemplateData(opts, res)
	if opts.StandinPatternsFile != "" {
		raw, err := os.ReadFile(opts.StandinPatternsFile)
		if err != nil {
			return "", fmt.Errorf("reading stand-in patterns file: %w", err)
		}
		data.StandinPatterns = "    " + strings.ReplaceAll(strings.TrimRight(string(raw), "\n"), "\n", "\n    ")
	}

	tmpl, err := template.New("k8s").Parse(string(tmplData))
	if err != nil {
		return "", fmt.Errorf("parsing k8s template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("rendering k8s template: %w", err)
	}
	opts.PassthroughKeys = data.KeyEnvs
	return buf.String(), nil
}

// availableOnCluster reports whether a model of provider at baseURL can be
// served by a cluster installed with --provider clusterProvider: ollama needs
// its own base_url (a cluster has no default Ollama URL) and copilot needs
// --provider copilot.
func availableOnCluster(provider, baseURL, clusterProvider string) bool {
	switch provider {
	case models.UpstreamOllama:
		return baseURL != ""
	case models.UpstreamCopilot:
		return clusterProvider == "copilot"
	}
	return true
}

// DeleteNamespace removes the namespace (and everything in it) installed by RenderManifests.
func DeleteNamespace(ns string) error {
	out, err := exec.Command("kubectl", "delete", "namespace", ns, "--ignore-not-found=true").CombinedOutput()
	if err != nil {
		return fmt.Errorf("kubectl delete namespace failed: %w (output: %s)", err, string(out))
	}
	return nil
}

// ExistingSecretValue returns the decoded value of key in Secret name/ns, or
// "" when the Secret, the key or the cluster is unavailable. It lets a
// re-install keep generated or user-provided secrets instead of replacing them.
func ExistingSecretValue(ns, name, key string) string {
	out, err := exec.Command("kubectl", "-n", ns, "get", "secret", name, "-o", "jsonpath={.data."+strings.ReplaceAll(key, ".", "\\.")+"}").Output()
	if err != nil {
		return ""
	}
	dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	if err != nil {
		return ""
	}
	return string(dec)
}

// ReuseExistingSecrets fills unset secret fields of opts from the Secrets a
// previous install created in opts.Namespace, so that re-running install does
// not rotate the Stand-In salt, drop the Copilot token or change the
// request-log Postgres password that the existing PVC still expects.
func ReuseExistingSecrets(opts *ClusterOptions) {
	if opts.StandinSalt == "" {
		opts.StandinSalt = ExistingSecretValue(opts.Namespace, "stand-in", "salt")
	}
	if opts.Provider == "copilot" && opts.CopilotToken == "" {
		opts.CopilotToken = ExistingSecretValue(opts.Namespace, "convergence-copilot", "GH_COPILOT_TOKEN")
	}
	if opts.RequestLogPostgres && opts.RequestLogPGPassword == "" {
		opts.RequestLogPGPassword = ExistingSecretValue(opts.Namespace, "pinball-optimizer-db", "password")
	}
}

func ApplyManifests(manifests string) error {
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = bytes.NewBufferString(manifests)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("kubectl apply failed: %w (output: %s)", err, string(out))
	}
	return nil
}

func DeleteManifests(manifests string) error {
	cmd := exec.Command("kubectl", "delete", "-f", "-")
	cmd.Stdin = bytes.NewBufferString(manifests)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("kubectl delete failed: %w (output: %s)", err, string(out))
	}
	return nil
}

// ExtProcTimeoutValue is the effective ext_proc requestTimeout for templates.
func (o *ClusterOptions) ExtProcTimeoutValue() string {
	return config.ExtProcTimeoutOrDefault(o.ExtProcTimeout)
}

// labelPair matches a Kubernetes label "key=value" (optional DNS prefix on the key).
var labelPair = regexp.MustCompile(`^([a-z0-9A-Z]([-a-z0-9A-Z.]*[a-z0-9A-Z])?/)?[a-z0-9A-Z]([-a-z0-9A-Z_.]{0,61}[a-z0-9A-Z])?=[a-z0-9A-Z]([-a-z0-9A-Z_.]{0,61}[a-z0-9A-Z])?$`)

// ServiceMonitorLabelMap splits ServiceMonitorLabels into key/value pairs for templates.
func (o *ClusterOptions) ServiceMonitorLabelMap() map[string]string {
	m := make(map[string]string, len(o.ServiceMonitorLabels))
	for _, l := range o.ServiceMonitorLabels {
		k, v, _ := strings.Cut(l, "=")
		m[k] = v
	}
	return m
}

const serviceMonitorCRD = "servicemonitors.monitoring.coreos.com"

// CheckServiceMonitorCRD fails when the prometheus-operator ServiceMonitor CRD
// is not installed, so the whole apply does not abort halfway through.
func CheckServiceMonitorCRD() error {
	out, err := exec.Command("kubectl", "get", "crd", serviceMonitorCRD, "-o", "name").CombinedOutput()
	if err != nil {
		return fmt.Errorf("--service-monitor needs the prometheus-operator CRD %s, which this cluster does not have (install kube-prometheus-stack or drop the flag): %s", serviceMonitorCRD, strings.TrimSpace(string(out)))
	}
	return nil
}

// CheckPassthroughSecret fails when Secret ns/name is missing, or when one of
// keys, the api_key_env names (OPENROUTER_API_KEY included) the pods read from
// it, is absent or empty, so that new pods neither sit in
// CreateContainerConfigError nor start with an empty key. kubectl fetches the
// Secret and runs the template, so only the names of the non-empty keys reach
// convergence; values are never parsed, printed or kept. With no keys there is
// nothing to check.
func CheckPassthroughSecret(ns, name string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	out, err := exec.Command("kubectl", "-n", ns, "get", "secret", name, "-o",
		`go-template={{range $k, $v := .data}}{{if $v}}{{$k}}{{"\n"}}{{end}}{{end}}`).Output()
	if err != nil {
		var stderr string
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderr = strings.TrimSpace(string(exitErr.Stderr))
		}
		if !strings.Contains(stderr, "NotFound") {
			return fmt.Errorf("checking passthrough Secret %s/%s: %w (output: %s)", ns, name, err, stderr)
		}
		lits := make([]string, len(keys))
		for i, k := range keys {
			lits[i] = "--from-literal=" + k + "=<value>"
		}
		return fmt.Errorf("passthrough Secret %s/%s (--passthrough-secret) not found, but --models-file needs %s from it; create it before installing (run kubectl create namespace %s first if the namespace is new): kubectl -n %s create secret generic %s %s",
			ns, name, strings.Join(keys, ", "), ns, ns, name, strings.Join(lits, " "))
	}
	have := map[string]bool{}
	for _, k := range strings.Fields(string(out)) {
		have[k] = true
	}
	var missing, patch []string
	for _, k := range keys {
		if !have[k] {
			missing = append(missing, k)
			patch = append(patch, `"`+k+`":"<value>"`)
		}
	}
	if len(missing) > 0 {
		them := "it"
		if len(missing) > 1 {
			them = "them"
		}
		return fmt.Errorf("passthrough Secret %s/%s lacks %s, which --models-file needs (an empty value counts as missing); set %s before installing: kubectl -n %s patch secret %s --type merge -p '{\"stringData\":{%s}}'",
			ns, name, strings.Join(missing, ", "), them, ns, name, strings.Join(patch, ","))
	}
	return nil
}

// cpuQuantity matches Kubernetes CPU quantities: whole/decimal cores or millicores.
var cpuQuantity = regexp.MustCompile(`^([0-9]+(\.[0-9]+)?|[0-9]+m)$`)

// StandinCPURequestValue is Stand-In's effective CPU request for templates.
func (o *ClusterOptions) StandinCPURequestValue() string {
	return orDefault(o.StandinCPURequest, "50m")
}

// StandinCPULimitValue is Stand-In's effective CPU limit for templates.
func (o *ClusterOptions) StandinCPULimitValue() string { return orDefault(o.StandinCPULimit, "500m") }

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
