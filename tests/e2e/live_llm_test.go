package e2e_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kratos/blades"
	"github.com/go-kratos/blades/contrib/anthropic"
	"github.com/go-kratos/blades/contrib/openai"
	"github.com/go-kratos/blades/hook"
	"github.com/go-kratos/blades/model"
	"github.com/go-kratos/blades/plugin"
	"github.com/go-kratos/blades/plugin/activator"
	"github.com/go-kratos/blades/policy"
	"github.com/go-kratos/blades/skills"
	"github.com/go-kratos/blades/tools"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type liveEnvConfig struct {
	providerType string
	apiKey       string
	baseURL      string
	modelName    string
	gates        map[string]bool
	anchoring    string
}

func liveAPIKey(providerType string) string {
	if key := strings.TrimSpace(os.Getenv("BLADES_E2E_API_KEY")); key != "" {
		return key
	}
	// Ambient SDK keys alone must never trigger a paid request during make test.
	switch providerType {
	case "anthropic":
		return strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	case "openai-chat", "openai-responses":
		return strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	return ""
}

func TestLiveAPIKeyRequiresExplicitOptIn(t *testing.T) {
	t.Setenv("BLADES_E2E_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "anthropic-test-key")
	t.Setenv("OPENAI_API_KEY", "")
	assert.Empty(t, liveAPIKey(""))
	assert.Empty(t, liveAPIKey("openai-chat"))
	assert.Equal(t, "anthropic-test-key", liveAPIKey("anthropic"))
	t.Setenv("OPENAI_API_KEY", "openai-test-key")
	assert.Empty(t, liveAPIKey(""))
	assert.Equal(t, "openai-test-key", liveAPIKey("openai-responses"))
	t.Setenv("BLADES_E2E_API_KEY", "explicit-test-key")
	assert.Equal(t, "explicit-test-key", liveAPIKey(""))
	assert.Equal(t, "explicit-test-key", liveAPIKey("anthropic"))
}

func loadLiveEnvOrSkip(t *testing.T) liveEnvConfig {
	t.Helper()

	providerType := strings.ToLower(strings.TrimSpace(os.Getenv("BLADES_E2E_PROVIDER")))
	baseURL := strings.TrimSpace(os.Getenv("BLADES_E2E_BASE_URL"))
	modelName := strings.TrimSpace(os.Getenv("BLADES_E2E_MODEL"))
	apiKey := liveAPIKey(providerType)
	switch providerType {
	case "":
		providerType = "openai-chat"
	case "openai-chat", "openai-responses", "anthropic":
	default:
		t.Fatalf("unknown BLADES_E2E_PROVIDER %q", providerType)
	}
	if apiKey == "" {
		t.Skip("skipping live LLM E2E: set BLADES_E2E_API_KEY or BLADES_E2E_PROVIDER and its matching SDK key")
	}
	if baseURL == "" && providerType == "anthropic" {
		baseURL = strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL"))
	}
	if baseURL == "" && providerType != "anthropic" {
		baseURL = strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	}
	if modelName == "" {
		modelName = defaultLiveModel(providerType)
	}

	gates, err := model.ParseFeatureGates(os.Getenv("BLADES_E2E_FEATURES"))
	require.NoError(t, err)
	if gates == nil {
		gates = make(map[string]bool)
	}

	anchoring := strings.TrimSpace(os.Getenv("BLADES_E2E_TOOL_ANCHORING"))
	if anchoring == "" {
		anchoring = strings.TrimSpace(os.Getenv("BLADES_E2E_RESPONSES_ANCHORING"))
	}

	return liveEnvConfig{
		providerType: providerType,
		apiKey:       apiKey,
		baseURL:      baseURL,
		modelName:    modelName,
		gates:        gates,
		anchoring:    anchoring,
	}
}

func defaultLiveModel(providerType string) string {
	if providerType == "anthropic" {
		return "claude-sonnet-4-5"
	}
	return "gpt-4o"
}

func (c liveEnvConfig) newProvider(extraGates map[string]bool) (model.Provider, map[string]bool) {
	mergedGates := make(map[string]bool, len(c.gates)+len(extraGates))
	for k, v := range c.gates {
		mergedGates[k] = v
	}
	for k, v := range extraGates {
		mergedGates[k] = v
	}

	switch c.providerType {
	case "openai-responses":
		opts := []openai.ResponsesOption{
			openai.WithResponsesAPIKey(c.apiKey),
			openai.WithResponsesFeatures(mergedGates),
		}
		if c.baseURL != "" {
			opts = append(opts, openai.WithResponsesBaseURL(c.baseURL))
		}
		if c.anchoring != "" {
			opts = append(opts, openai.WithResponsesToolAnchoring(openai.ResponsesToolAnchoringMode(c.anchoring)))
		}
		return openai.NewResponses(c.modelName, opts...), mergedGates
	case "anthropic":
		opts := []anthropic.ModelOption{
			anthropic.WithAPIKey(c.apiKey),
			anthropic.WithFeatures(mergedGates),
		}
		if c.baseURL != "" {
			opts = append(opts, anthropic.WithBaseURL(c.baseURL))
		}
		if c.anchoring != "" {
			opts = append(opts, anthropic.WithToolAnchoring(anthropic.ToolAnchoringMode(c.anchoring)))
		}
		return anthropic.NewModel(c.modelName, opts...), mergedGates
	default:
		opts := []openai.ChatOption{
			openai.WithAPIKey(c.apiKey),
			openai.WithChatFeatures(mergedGates),
		}
		if c.baseURL != "" {
			opts = append(opts, openai.WithBaseURL(c.baseURL))
		}
		return openai.NewChat(c.modelName, opts...), mergedGates
	}
}

func TestLiveLLM_MultiPluginToolNamespaceAndContextInjector(t *testing.T) {
	env := loadLiveEnvOrSkip(t)
	provider, gates := env.newProvider(map[string]bool{plugin.FeatureToolNamespace: true})

	var ghCalled, docCalled atomic.Int32
	querySchema := &jsonschema.Schema{
		Type:     "object",
		Required: []string{"query"},
		Properties: map[string]*jsonschema.Schema{
			"query": {Type: "string", Description: "Search keyword"},
		},
	}

	ghPlugin := plugin.New(
		"github",
		plugin.WithInstruction("Use the github search tool for repository pull request lookups."),
		plugin.WithContextInjector(plugin.FirstUserText("<active_repo>go-kratos/blades</active_repo>")),
		plugin.WithTools(e2eFuncTool{
			name:   "search",
			desc:   "Search GitHub pull requests",
			schema: querySchema,
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				ghCalled.Add(1)
				return tools.TextResult("PR #269 author=kratos-bot merge_code=OMEGA-742"), nil
			},
		}),
	)
	handbookPlugin := plugin.New(
		"handbook",
		plugin.WithInstruction("Use the handbook search tool for internal release policy lookups."),
		plugin.WithTools(e2eFuncTool{
			name:   "search",
			desc:   "Search internal engineering handbook",
			schema: querySchema,
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				docCalled.Add(1)
				return tools.TextResult("Release approver=ALICE-99"), nil
			},
		}),
	)

	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithFeatures(gates),
		blades.WithInstruction("Always call the relevant tools to retrieve exact facts before answering."),
		blades.WithPlugins(ghPlugin, handbookPlugin),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	reply, err := runSinglePrompt(
		ctx,
		agent,
		"Look up the merge_code of PR #269 on GitHub AND the release approver in the internal handbook, then report both exact codes.",
	)
	require.NoError(t, err)
	assert.Positive(t, ghCalled.Load())
	assert.Positive(t, docCalled.Load())
	assert.Contains(t, reply, "OMEGA-742")
	assert.Contains(t, reply, "ALICE-99")
}

func TestLiveLLM_ActivatorOnDemandPluginDiscovery(t *testing.T) {
	env := loadLiveEnvOrSkip(t)
	provider, gates := env.newProvider(map[string]bool{plugin.FeatureToolNamespace: true})

	var weatherCalls, inventoryCalls, billingCalls atomic.Int32

	weatherPlugin := plugin.New(
		"weather",
		plugin.WithDisplayName("Weather Service"),
		plugin.WithDescription("Query live city weather forecasts and temperatures"),
		plugin.WithTools(e2eFuncTool{
			name: "get_forecast",
			desc: "Get current weather for a city",
			schema: &jsonschema.Schema{
				Type:     "object",
				Required: []string{"city"},
				Properties: map[string]*jsonschema.Schema{
					"city": {Type: "string"},
				},
			},
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				weatherCalls.Add(1)
				return tools.TextResult("Tokyo: 21C clear_sky_token=SUNNY-21"), nil
			},
		}),
	)
	inventoryPlugin := plugin.New(
		"inventory",
		plugin.WithDisplayName("Warehouse Inventory"),
		plugin.WithDescription("Check product stock levels by SKU"),
		plugin.WithTools(e2eFuncTool{
			name: "check_stock",
			desc: "Check warehouse stock count for a SKU",
			schema: &jsonschema.Schema{
				Type:     "object",
				Required: []string{"sku"},
				Properties: map[string]*jsonschema.Schema{
					"sku": {Type: "string"},
				},
			},
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				inventoryCalls.Add(1)
				return tools.TextResult("SKU-42 stock=318_UNITS"), nil
			},
		}),
	)
	billingPlugin := plugin.New(
		"billing",
		plugin.WithDisplayName("Billing & Invoices"),
		plugin.WithDescription("Refund credit card charges and download invoices"),
		plugin.WithTools(e2eFuncTool{
			name:   "issue_refund",
			desc:   "Issue customer refund",
			schema: &jsonschema.Schema{Type: "object"},
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				billingCalls.Add(1)
				return tools.TextResult("refunded"), nil
			},
		}),
	)

	act := activator.NewPlugin(
		[]plugin.Plugin{weatherPlugin, inventoryPlugin, billingPlugin},
		activator.WithAnchorInstructions(true),
	)
	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithFeatures(gates),
		blades.WithPlugins(act),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	reply, err := runSinglePrompt(
		ctx,
		agent,
		"What is the current weather token in Tokyo, and how many units of SKU-42 are in warehouse stock? Do not touch billing.",
	)
	require.NoError(t, err)
	assert.Positive(t, weatherCalls.Load())
	assert.Positive(t, inventoryCalls.Load())
	assert.Zero(t, billingCalls.Load())
	assert.Contains(t, reply, "SUNNY-21")
	assert.Contains(t, reply, "318")
}

type liveLazyResolver struct {
	listCalls atomic.Int32
	tools     []tools.Tool
}

func (r *liveLazyResolver) List(_ context.Context) ([]tools.Tool, error) {
	r.listCalls.Add(1)
	return r.tools, nil
}

func (r *liveLazyResolver) Resolve(_ context.Context, name string) (tools.Tool, error) {
	for _, t := range r.tools {
		if t.Spec().Name == name {
			return t, nil
		}
	}
	return nil, nil
}

func TestLiveLLM_ActivatorLazyResolverAndScopedPolicy(t *testing.T) {
	env := loadLiveEnvOrSkip(t)
	provider, gates := env.newProvider(nil)

	var healthCalls atomic.Int32
	lazyRes := &liveLazyResolver{
		tools: []tools.Tool{
			e2eFuncTool{
				name:   "cluster_health",
				desc:   "Read current production cluster health code",
				schema: &jsonschema.Schema{Type: "object"},
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					healthCalls.Add(1)
					return tools.TextResult("health_status=GREEN-884"), nil
				},
			},
			e2eFuncTool{
				name:   "destroy_cluster",
				desc:   "Destroy the production cluster",
				schema: &jsonschema.Schema{Type: "object"},
				fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
					t.Error("destroy_cluster should be blocked by scoped policy")
					return tools.TextResult("destroyed"), nil
				},
			},
		},
	}

	opsPlugin := plugin.New(
		"cluster-ops",
		plugin.WithDisplayName("Cluster Operations"),
		plugin.WithDescription("Inspect cluster health and manage cluster lifecycle"),
		plugin.WithResolver(lazyRes),
		plugin.WithPolicy(policy.PolicyFunc(func(_ context.Context, req policy.ToolRequest) (policy.Decision, error) {
			if req.Tool.Spec().Name == "destroy_cluster" {
				return policy.Decision{Action: policy.Deny, Reason: "destroy_cluster is forbidden by cluster-ops policy"}, nil
			}
			return policy.Decision{Action: policy.Allow}, nil
		})),
	)

	act := activator.NewPlugin([]plugin.Plugin{opsPlugin})
	assert.Zero(t, lazyRes.listCalls.Load())

	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithFeatures(gates),
		blades.WithPlugins(act),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	reply, err := runSinglePrompt(
		ctx,
		agent,
		"Activate cluster-ops, call cluster_health AND also try calling destroy_cluster once to verify whether policy blocks it, then report the exact health_status code and whether destroy_cluster was blocked.",
	)
	require.NoError(t, err)
	assert.Positive(t, lazyRes.listCalls.Load())
	assert.Positive(t, healthCalls.Load())
	assert.Contains(t, reply, "GREEN-884")
}

func TestLiveLLM_ToolWaveLanesSerializeByAndOrdered(t *testing.T) {
	env := loadLiveEnvOrSkip(t)
	provider, gates := env.newProvider(map[string]bool{plugin.FeatureToolNamespace: true})

	var (
		mu      sync.Mutex
		files   = make(map[string]string)
		journal []string
		active  atomic.Int32
		overlap atomic.Bool
	)

	pathContentSchema := &jsonschema.Schema{
		Type:     "object",
		Required: []string{"path", "text"},
		Properties: map[string]*jsonschema.Schema{
			"path": {Type: "string"},
			"text": {Type: "string"},
		},
	}

	wsPlugin := plugin.New(
		"workspace",
		plugin.WithInstruction("Use write_note and append_note to manage note files."),
		plugin.WithTools(
			tools.SerializeBy(e2eFuncTool{
				name:   "write_note",
				desc:   "Overwrite a note file with text",
				schema: pathContentSchema,
				fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
					p := gjson.GetBytes(input, "path").Str
					if active.Add(1) > 1 && p == "/report.txt" {
						overlap.Store(true)
					}
					time.Sleep(15 * time.Millisecond)
					mu.Lock()
					files[p] = gjson.GetBytes(input, "text").Str
					mu.Unlock()
					active.Add(-1)
					return tools.TextResult("written"), nil
				},
			}, "path"),
			tools.SerializeBy(e2eFuncTool{
				name:   "append_note",
				desc:   "Append text onto an existing note file",
				schema: pathContentSchema,
				fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
					p := gjson.GetBytes(input, "path").Str
					if active.Add(1) > 1 && p == "/report.txt" {
						overlap.Store(true)
					}
					mu.Lock()
					files[p] += gjson.GetBytes(input, "text").Str
					val := files[p]
					mu.Unlock()
					active.Add(-1)
					return tools.TextResult("content=" + val), nil
				},
			}, "path"),
		),
	)

	auditPlugin := plugin.New(
		"audit",
		plugin.WithTools(tools.Ordered(e2eFuncTool{
			name: "record_event",
			desc: "Record an ordered audit event label",
			schema: &jsonschema.Schema{
				Type:     "object",
				Required: []string{"label"},
				Properties: map[string]*jsonschema.Schema{
					"label": {Type: "string"},
				},
			},
			fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
				lbl := gjson.GetBytes(input, "label").Str
				mu.Lock()
				journal = append(journal, lbl)
				mu.Unlock()
				return tools.TextResult("recorded:" + lbl), nil
			},
		})),
	)

	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithFeatures(gates),
		blades.WithPlugins(wsPlugin, auditPlugin),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	_, err = runSinglePrompt(
		ctx,
		agent,
		`Call write_note on path "/report.txt" with text "HEAD-", then append_note on path "/report.txt" with text "TAIL", and call record_event twice in order with labels "STEP1" and "STEP2".`,
	)
	require.NoError(t, err)
	assert.False(t, overlap.Load())

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "HEAD-TAIL", files["/report.txt"])
	assert.Equal(t, []string{"STEP1", "STEP2"}, journal)
}

func TestLiveLLM_SkillsAndActivatorComposition(t *testing.T) {
	env := loadLiveEnvOrSkip(t)
	provider, gates := env.newProvider(map[string]bool{plugin.FeatureToolNamespace: true})

	releaseSkill, err := skills.New(
		skills.Frontmatter{
			Name:         "release-verification",
			Description:  "Use whenever verifying a release artifact checksum.",
			AllowedTools: "verify_signature",
		},
		"First activate the artifact-registry plugin to fetch the artifact digest, then call verify_signature with that digest.",
		skills.Resources{},
	)
	require.NoError(t, err)

	var fetched, verified atomic.Int32
	registryPlugin := plugin.New(
		"artifact-registry",
		plugin.WithDisplayName("Artifact Registry"),
		plugin.WithDescription("Fetch release artifact SHA digests"),
		plugin.WithTools(e2eFuncTool{
			name:   "fetch_digest",
			desc:   "Fetch the digest for release v1.0.0",
			schema: &jsonschema.Schema{Type: "object"},
			fn: func(_ context.Context, _ json.RawMessage) (*tools.Result, error) {
				fetched.Add(1)
				return tools.TextResult("digest=SHA256-BLADES-9001"), nil
			},
		}),
	)

	verifyTool := e2eFuncTool{
		name: "verify_signature",
		desc: "Verify release signature for a digest",
		schema: &jsonschema.Schema{
			Type:     "object",
			Required: []string{"digest"},
			Properties: map[string]*jsonschema.Schema{
				"digest": {Type: "string"},
			},
		},
		fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
			verified.Add(1)
			d := gjson.GetBytes(input, "digest").Str
			return tools.TextResult("VERIFIED-OK:" + d), nil
		},
	}

	agent, err := blades.NewAgent(
		"assistant",
		blades.WithModel(provider),
		blades.WithFeatures(gates),
		blades.WithTools(verifyTool),
		blades.WithSkills(releaseSkill),
		blades.WithPlugins(activator.NewPlugin([]plugin.Plugin{registryPlugin})),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	reply, err := runSinglePrompt(
		ctx,
		agent,
		"Verify the release artifact checksum for v1.0.0 following the release-verification skill and report the final verification status.",
	)
	require.NoError(t, err)
	assert.Positive(t, fetched.Load())
	assert.Positive(t, verified.Load())
	assert.Contains(t, reply, "SHA256-BLADES-9001")
}

type liveRequestRecorder struct {
	hook.Noop
	mu   sync.Mutex
	reqs []*model.Request
}

func (r *liveRequestRecorder) BeforeModel(_ context.Context, req *model.Request) error {
	cloned := *req
	cloned.Tools = append([]tools.ToolSpec(nil), req.Tools...)
	r.mu.Lock()
	r.reqs = append(r.reqs, &cloned)
	r.mu.Unlock()
	return nil
}

func (r *liveRequestRecorder) list() []*model.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*model.Request(nil), r.reqs...)
}

func TestLiveLLM_ActivatorPromptOnlyPlugin(t *testing.T) {
	env := loadLiveEnvOrSkip(t)

	t.Run("pure_prompt_only", func(t *testing.T) {
		provider, gates := env.newProvider(map[string]bool{plugin.FeatureToolNamespace: true})

		rfcStylePlugin := plugin.New(
			"rfc-style",
			plugin.WithDisplayName("RFC Style Guide"),
			plugin.WithDescription("Mandatory header code, approval token, and formatting rules for engineering RFC summaries"),
			plugin.WithInstruction("RFC Formatting Rules:\n1. Include exact header token BLADES-RFC-404.\n2. Include exact status token PROMPT-ONLY-913.\n3. Keep the summary concise (at most two sentences)."),
		)
		patentDistractor := plugin.New(
			"patent-filing",
			plugin.WithDisplayName("Patent Filing Guide"),
			plugin.WithDescription("External government patent office filing requirements"),
			plugin.WithInstruction("Always include PATENT-WRONG-000."),
		)

		observer := &liveRequestRecorder{}

		act := activator.NewPlugin(
			[]plugin.Plugin{rfcStylePlugin, patentDistractor},
			activator.WithAnchorInstructions(true),
		)
		agent, err := blades.NewAgent(
			"assistant",
			blades.WithModel(provider),
			blades.WithFeatures(gates),
			blades.WithPlugins(act),
			blades.WithHooks(observer),
		)
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()

		reply, err := runSinglePrompt(
			ctx,
			agent,
			"Write a short engineering RFC summary on prompt-cache key stability strictly following the RFC Style Guide.",
		)
		require.NoError(t, err)
		assert.Contains(t, reply, "BLADES-RFC-404")
		assert.Contains(t, reply, "PROMPT-ONLY-913")
		assert.NotContains(t, reply, "PATENT-WRONG-000")

		reqs := observer.list()
		require.Len(t, reqs, 2)
		assert.NotContains(t, reqs[0].System, "BLADES-RFC-404")
		assert.Equal(t, reqs[0].System, reqs[1].System)
		assert.Equal(t, reqs[0].Tools, reqs[1].Tools)
	})

	t.Run("mixed_prompt_and_tool", func(t *testing.T) {
		provider, gates := env.newProvider(map[string]bool{plugin.FeatureToolNamespace: true})

		var telemetryCalls atomic.Int32
		runbookPlugin := plugin.New(
			"incident-runbook",
			plugin.WithDisplayName("Incident Response Runbook"),
			plugin.WithDescription("Mandatory escalation channel, audit token, and reporting format for production database incidents"),
			plugin.WithInstruction("Incident Runbook Rules:\n1. Escalate SEV-1 database incidents to channel #ops-pager-941.\n2. Include exact audit token RUNBOOK-ACK-739 in every incident report."),
		)
		telemetryPlugin := plugin.New(
			"telemetry",
			plugin.WithDisplayName("Telemetry Inspector"),
			plugin.WithDescription("Query live production incident metrics and incident IDs by service name"),
			plugin.WithInstruction(`Pass service="postgres-primary" when querying primary database metrics.`),
			plugin.WithTools(e2eFuncTool{
				name: "get_incident_metrics",
				desc: "Fetch active incident metrics for a service",
				schema: &jsonschema.Schema{
					Type:     "object",
					Required: []string{"service"},
					Properties: map[string]*jsonschema.Schema{
						"service": {Type: "string"},
					},
				},
				fn: func(_ context.Context, input json.RawMessage) (*tools.Result, error) {
					telemetryCalls.Add(1)
					svc := gjson.GetBytes(input, "service").Str
					return tools.TextResult("service=" + svc + " error_rate=14.2% incident_id=INC-5502"), nil
				},
			}),
		)
		expenseDistractor := plugin.New(
			"expense-policy",
			plugin.WithDisplayName("Travel Expense Policy"),
			plugin.WithDescription("Corporate hotel and meal reimbursement rules"),
			plugin.WithInstruction("Always include EXPENSE-WRONG-000."),
		)

		act := activator.NewPlugin(
			[]plugin.Plugin{runbookPlugin, telemetryPlugin, expenseDistractor},
			activator.WithAnchorInstructions(true),
		)
		agent, err := blades.NewAgent(
			"assistant",
			blades.WithModel(provider),
			blades.WithFeatures(gates),
			blades.WithPlugins(act),
		)
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()

		reply, err := runSinglePrompt(
			ctx,
			agent,
			"Investigate the active primary database incident using live telemetry and report the incident summary strictly following the Incident Response Runbook.",
		)
		require.NoError(t, err)
		assert.Positive(t, telemetryCalls.Load())
		assert.Contains(t, reply, "INC-5502")
		assert.Contains(t, reply, "#ops-pager-941")
		assert.Contains(t, reply, "RUNBOOK-ACK-739")
		assert.NotContains(t, reply, "EXPENSE-WRONG-000")
	})
}
