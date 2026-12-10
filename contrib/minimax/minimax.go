// Package minimax provides first-class helpers that adapt MiniMax models to
// the generic model.Provider interface.
//
// MiniMax exposes both an OpenAI-compatible chat completion endpoint and an
// Anthropic-compatible messages endpoint, served from two regions. NewModel
// builds a provider on the OpenAI-compatible endpoint, while NewAnthropicModel
// builds one on the Anthropic-compatible endpoint. Both default their base URL
// to the selected Region.
package minimax

import (
	"github.com/go-kratos/blades/contrib/anthropic"
	"github.com/go-kratos/blades/contrib/openai"
	"github.com/go-kratos/blades/model"
)

// Region identifies a MiniMax service region.
type Region string

const (
	// RegionGlobal is the global (international) MiniMax service.
	RegionGlobal Region = "global_en"
	// RegionChina is the mainland China MiniMax service.
	RegionChina Region = "cn_zh"
)

// Model identifiers exposed by this package.
const (
	// ModelM4 is the adaptive-thinking multimodal model.
	ModelM4 = "MiniMax-M4"
	// ModelM3 is the model with a one-million token context window and
	// text, image and video input.
	ModelM3 = "MiniMax-M3"
	// ModelM27 is the lighter always-on reasoning model.
	ModelM27 = "MiniMax-M2.7"
)

// DefaultModel is the recommended default text model.
const DefaultModel = ModelM3

// Thinking modes advertised by MiniMax models.
const (
	ThinkingAdaptive = "adaptive"
	ThinkingDisabled = "disabled"
	ThinkingAlwaysOn = "always_on"
)

// Endpoint holds the per-region base URLs and documentation root.
type Endpoint struct {
	// OpenAIBaseURL is the OpenAI-compatible chat completion base URL.
	OpenAIBaseURL string
	// AnthropicBaseURL is the Anthropic-compatible messages base URL.
	AnthropicBaseURL string
	// DocsRoot is the region documentation root.
	DocsRoot string
}

// Endpoints maps each region to its base URLs.
var Endpoints = map[Region]Endpoint{
	RegionGlobal: {
		OpenAIBaseURL:    "https://api.minimax.io/v1",
		AnthropicBaseURL: "https://api.minimax.io/anthropic",
		DocsRoot:         "https://platform.minimax.io/docs",
	},
	RegionChina: {
		OpenAIBaseURL:    "https://api.minimaxi.com/v1",
		AnthropicBaseURL: "https://api.minimaxi.com/anthropic",
		DocsRoot:         "https://platform.minimaxi.com/docs",
	},
}

// Pricing captures the USD cost per one million tokens.
type Pricing struct {
	Input     float64
	Output    float64
	CacheRead float64
	// CacheWrite is nil when the model does not price cache writes separately.
	CacheWrite *float64
}

// ModelInfo describes a MiniMax text model.
type ModelInfo struct {
	// ContextWindow is the maximum number of tokens the model accepts.
	ContextWindow int
	// Pricing is the USD cost per one million tokens.
	Pricing Pricing
	// InputModalities lists the accepted input modalities.
	InputModalities []string
	// Thinking lists the supported thinking modes.
	Thinking []string
}

// Models describes the text models exposed by this package.
var Models = map[string]ModelInfo{
	ModelM4: {
		ContextWindow:   1000000,
		Pricing:         Pricing{Input: 0.8, Output: 3.1, CacheRead: 0.05},
		InputModalities: []string{"text", "image", "video"},
		Thinking:        []string{ThinkingAdaptive},
	},
	ModelM3: {
		ContextWindow:   1000000,
		Pricing:         Pricing{Input: 0.6, Output: 2.4, CacheRead: 0.12, CacheWrite: nil},
		InputModalities: []string{"text", "image", "video"},
		Thinking:        []string{ThinkingAdaptive, ThinkingDisabled},
	},
	ModelM27: {
		ContextWindow:   204800,
		Pricing:         Pricing{Input: 0.3, Output: 1.2, CacheRead: 0.06, CacheWrite: floatPtr(0.375)},
		InputModalities: []string{"text"},
		Thinking:        []string{ThinkingAlwaysOn},
	},
}

func floatPtr(v float64) *float64 { return &v }

// Config configures a MiniMax provider. Region selects the service region and
// defaults to RegionGlobal. BaseURL, when set, overrides the region base URL.
// The remaining fields are forwarded to the underlying transport.
type Config struct {
	// Region selects the MiniMax service region. Defaults to RegionGlobal.
	Region Region
	// APIKey is the MiniMax API key. When empty the underlying client falls
	// back to its own environment-variable lookup.
	APIKey string
	// BaseURL overrides the region base URL when non-empty.
	BaseURL string
	// MaxOutputTokens caps generation. Messages requests default to 4096 when unset.
	MaxOutputTokens int64
	// Temperature is the sampling temperature applied when greater than 0.
	Temperature float64
	// TopP is the nucleus sampling probability applied when greater than 0.
	TopP float64
	// StopSequences are sequences that stop generation.
	StopSequences []string
}

// resolveRegion returns a known region, defaulting to RegionGlobal.
func resolveRegion(r Region) Region {
	if _, ok := Endpoints[r]; ok {
		return r
	}
	return RegionGlobal
}

// openAIBaseURL resolves the OpenAI-compatible base URL for the config.
func (c Config) openAIBaseURL() string {
	if c.BaseURL != "" {
		return c.BaseURL
	}
	return Endpoints[resolveRegion(c.Region)].OpenAIBaseURL
}

// anthropicBaseURL resolves the Anthropic-compatible base URL for the config.
func (c Config) anthropicBaseURL() string {
	if c.BaseURL != "" {
		return c.BaseURL
	}
	return Endpoints[resolveRegion(c.Region)].AnthropicBaseURL
}

// NewModel builds a MiniMax provider on the OpenAI-compatible chat endpoint.
func NewModel(name string, config Config) model.Provider {
	return openai.NewChat(name, func(c *openai.ChatConfig) {
		c.BaseURL = config.openAIBaseURL()
		c.APIKey = config.APIKey
		c.MaxOutputTokens = config.MaxOutputTokens
		c.Temperature = config.Temperature
		c.TopP = config.TopP
		c.StopSequences = config.StopSequences
	})
}

// NewAnthropicModel builds a MiniMax provider on the Anthropic-compatible
// messages endpoint.
func NewAnthropicModel(name string, config Config) model.Provider {
	return anthropic.NewModel(name, func(c *anthropic.Config) {
		c.BaseURL = config.anthropicBaseURL()
		c.APIKey = config.APIKey
		c.MaxOutputTokens = config.MaxOutputTokens
		if c.MaxOutputTokens <= 0 {
			// The Messages API requires a positive output token budget.
			c.MaxOutputTokens = 4096
		}
		c.Temperature = config.Temperature
		c.TopP = config.TopP
		c.StopSequences = config.StopSequences
	})
}
