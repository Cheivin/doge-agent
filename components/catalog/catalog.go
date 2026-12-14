// Package catalog 内置厂商与模型目录：纯数据，只依赖 ai。目录是 doge 的取舍，
// 做成叶子包后运行时与这份具体目录解耦，使用者可整体替换。
//
// 数据为 2026-12 时点的官方定价（峰段/标准档），上下文与输出上限取官方页口径；
// 档位映射按各家协议实测参数声明：openai-responses 用 reasoning.effort 字符串，
// anthropic-messages（含 5.x 自适应思考与 MiniMax）用 output_config.effort 补丁，
// openai-completions 用 reasoning_effort / enable_thinking merge patch。
package catalog

import "github.com/Cheivin/agentkit/loop/ai"

// responsesEffort doge 级别 → Responses reasoning.effort 字符串
func responsesEffort(levels map[string]string) map[string]any {
	out := make(map[string]any, len(levels))
	for k, v := range levels {
		out[k] = v
	}
	return out
}

// completionsEffort doge 级别 → reasoning_effort merge patch
func completionsEffort(levels map[string]string) map[string]any {
	out := make(map[string]any, len(levels))
	for k, v := range levels {
		out[k] = map[string]any{"reasoning_effort": v}
	}
	return out
}

// anthropicEffort doge 级别 → output_config.effort merge patch
func anthropicEffort(levels map[string]string) map[string]any {
	out := make(map[string]any, len(levels))
	for k, v := range levels {
		out[k] = map[string]any{"output_config": map[string]any{"effort": v}}
	}
	return out
}

// 常用档位阶梯（doge 级别 → 厂商 effort 值）
var (
	effortFull             = map[string]string{"minimal": "minimal", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max"}
	effortNoMax            = map[string]string{"minimal": "minimal", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh"}
	effortBasic            = map[string]string{"low": "low", "medium": "medium", "high": "high"}
	effortAnthropic        = map[string]string{"low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max"}
	effortAnthropicNoXhigh = map[string]string{"low": "low", "medium": "medium", "high": "high", "max": "max"}
	// low/high/max 三档服务（DeepSeek/Kimi/GLM）：缺省 high 或 max
	effortLowHighMax = map[string]string{"minimal": "low", "low": "low", "medium": "high", "high": "high", "xhigh": "max"}
	// low/high/xhigh 三档服务（Qwen）
	effortLowHighXhigh = map[string]string{"minimal": "low", "low": "low", "medium": "high", "high": "high", "xhigh": "xhigh"}
)

// BuiltinModels is the static model catalog: OpenAI + Anthropic via their
// native APIs, plus OpenAI-compatible services (Chat Completions).
// Costs are approximate $/M tokens.
var builtinModels = []*ai.Model{
	// OpenAI (Responses API)
	{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1050000, MaxTokens: 128000,
		ThinkingLevelMap: responsesEffort(effortFull),
		Cost:             ai.ModelCost{Input: 8, Output: 40}},
	{ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1050000, MaxTokens: 128000,
		ThinkingLevelMap: responsesEffort(effortNoMax),
		Cost:             ai.ModelCost{Input: 2, Output: 10}},
	{ID: "gpt-6.1-terra", Name: "GPT-6.1 Terra", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1050000, MaxTokens: 128000,
		ThinkingLevelMap: responsesEffort(effortBasic),
		Cost:             ai.ModelCost{Input: 1, Output: 5}},
	{ID: "gpt-6-luna", Name: "GPT-6 Luna", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1050000, MaxTokens: 128000,
		ThinkingLevelMap: responsesEffort(effortBasic),
		Cost:             ai.ModelCost{Input: 0.1, Output: 0.5}},
	{ID: "gpt-5.3-codex", Name: "GPT-5.3 Codex", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 400000, MaxTokens: 128000,
		ThinkingLevelMap: responsesEffort(effortNoMax),
		Cost:             ai.ModelCost{Input: 1.75, Output: 14}},
	{ID: "gpt-5.4-mini", Name: "GPT-5.4 Mini", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 400000, MaxTokens: 128000,
		ThinkingLevelMap: responsesEffort(effortBasic),
		Cost:             ai.ModelCost{Input: 0.75, Output: 4.5}},
	{ID: "gpt-5.4-nano", Name: "GPT-5.4 Nano", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 400000, MaxTokens: 128000,
		ThinkingLevelMap: responsesEffort(effortBasic),
		Cost:             ai.ModelCost{Input: 0.2, Output: 1.25}},
	{ID: "gpt-5.2", Name: "GPT-5.2", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 400000, MaxTokens: 128000,
		ThinkingLevelMap: responsesEffort(effortNoMax),
		Cost:             ai.ModelCost{Input: 1.75, Output: 14}},
	{ID: "gpt-4.1", Name: "GPT-4.1", API: ai.APIOpenAIResponses, Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 32768,
		Cost: ai.ModelCost{Input: 2, Output: 8}},

	// Anthropic (Messages API)：5.x 自适应思考恒开，档位走 output_config.effort
	{ID: "claude-fable-5-2", Name: "Claude Fable 5.2", API: ai.APIAnthropicMessages, Provider: "anthropic", BaseURL: "https://api.anthropic.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropic),
		Cost:             ai.ModelCost{Input: 8, Output: 40, CacheWrite: 10, CacheRead: 0.2}},
	{ID: "claude-opus-5-5", Name: "Claude Opus 5.5", API: ai.APIAnthropicMessages, Provider: "anthropic", BaseURL: "https://api.anthropic.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropic),
		Cost:             ai.ModelCost{Input: 4, Output: 20, CacheWrite: 8, CacheRead: 0.2}},
	{ID: "claude-sonnet-5-5", Name: "Claude Sonnet 5.5", API: ai.APIAnthropicMessages, Provider: "anthropic", BaseURL: "https://api.anthropic.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropic),
		Cost:             ai.ModelCost{Input: 2, Output: 10, CacheWrite: 2.5, CacheRead: 0.1}},
	{ID: "claude-haiku-5-5", Name: "Claude Haiku 5.5", API: ai.APIAnthropicMessages, Provider: "anthropic", BaseURL: "https://api.anthropic.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropic),
		Cost:             ai.ModelCost{Input: 0.1, Output: 0.5, CacheWrite: 0.125, CacheRead: 0.01}},
	{ID: "claude-sonnet-5", Name: "Claude Sonnet 5", API: ai.APIAnthropicMessages, Provider: "anthropic", BaseURL: "https://api.anthropic.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropic),
		Cost:             ai.ModelCost{Input: 2, Output: 10, CacheWrite: 2.5, CacheRead: 0.2}},
	{ID: "claude-opus-4-6", Name: "Claude Opus 4.6", API: ai.APIAnthropicMessages, Provider: "anthropic", BaseURL: "https://api.anthropic.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropicNoXhigh),
		Cost:             ai.ModelCost{Input: 5, Output: 25, CacheWrite: 6.25, CacheRead: 0.5}},

	// DeepSeek (OpenAI-compatible)：thinking 开关 + reasoning_effort low/high/max
	{ID: "deepseek-flash", Name: "DeepSeek Flash", API: ai.APIOpenAICompletions, Provider: "deepseek", BaseURL: "https://api.deepseek.com/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 131072,
		ThinkingLevelMap: offThinking(completionsEffort(effortLowHighMax)),
		Cost:             ai.ModelCost{Input: 0.15, Output: 0.6, CacheRead: 0.003}},
	{ID: "deepseek-v4-pro", Name: "DeepSeek V4 Pro", API: ai.APIOpenAICompletions, Provider: "deepseek", BaseURL: "https://api.deepseek.com/v1",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 1000000, MaxTokens: 131072,
		ThinkingLevelMap: offThinking(completionsEffort(effortLowHighMax)),
		Cost:             ai.ModelCost{Input: 0.66, Output: 1.98, CacheRead: 0.022}},

	// Qwen / DashScope (OpenAI-compatible)：enable_thinking + reasoning_effort
	{ID: "qwen4-max", Name: "Qwen4 Max", API: ai.APIOpenAICompletions, Provider: "qwen", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 131072,
		ThinkingLevelMap: qwen4EffortMap(),
		Cost:             ai.ModelCost{Input: 1.4, Output: 4.2}},
	{ID: "qwen3-coder-plus", Name: "Qwen3 Coder Plus", API: ai.APIOpenAICompletions, Provider: "qwen", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 262144, MaxTokens: 8192,
		Cost: ai.ModelCost{Input: 0.6, Output: 2.2}},

	// Moonshot (OpenAI-compatible)：恒思考，reasoning_effort low/high/max
	{ID: "kimi-k3.1-pro", Name: "Kimi K3.1 Pro", API: ai.APIOpenAICompletions, Provider: "moonshot", BaseURL: "https://api.moonshot.cn/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1048576, MaxTokens: 131072,
		ThinkingLevelMap: completionsEffort(effortLowHighMax),
		Cost:             ai.ModelCost{Input: 2, Output: 10, CacheRead: 0.2}},
	{ID: "kimi-k3", Name: "Kimi K3", API: ai.APIOpenAICompletions, Provider: "moonshot", BaseURL: "https://api.moonshot.cn/v1",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 1048576, MaxTokens: 131072,
		ThinkingLevelMap: completionsEffort(effortLowHighMax),
		Cost:             ai.ModelCost{Input: 3, Output: 15, CacheRead: 0.3}},

	// Zhipu GLM (OpenAI-compatible)：恒思考，reasoning_effort low/high/max
	{ID: "glm-5.3", Name: "GLM-5.3", API: ai.APIOpenAICompletions, Provider: "zhipu", BaseURL: "https://open.bigmodel.cn/api/paas/v4",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: completionsEffort(effortLowHighMax),
		Cost:             ai.ModelCost{Input: 1.4, Output: 4.4, CacheRead: 0.26}},
	{ID: "glm-4.6", Name: "GLM-4.6", API: ai.APIOpenAICompletions, Provider: "zhipu", BaseURL: "https://open.bigmodel.cn/api/paas/v4",
		Input: []string{"text", "image"}, ContextWindow: 200000, MaxTokens: 8192,
		Cost: ai.ModelCost{Input: 1, Output: 5}},

	// Z.ai (OpenAI-compatible)
	{ID: "glm-5.4", Name: "GLM-5.4", API: ai.APIOpenAICompletions, Provider: "zai", BaseURL: "https://api.z.ai/api/paas/v4",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: completionsEffort(effortLowHighMax),
		Cost:             ai.ModelCost{Input: 1.4, Output: 4.4, CacheRead: 0.26}},
	{ID: "glm-5.3-flash", Name: "GLM-5.3 Flash", API: ai.APIOpenAICompletions, Provider: "zai", BaseURL: "https://api.z.ai/api/paas/v4",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 1000000, MaxTokens: 128000,
		Cost: ai.ModelCost{Input: 0.15, Output: 0.5, CacheRead: 0.03}},

	// MiniMax (Anthropic-compatible endpoint)：恒思考，output_config.effort
	{ID: "MiniMax-M4", Name: "MiniMax M4", API: ai.APIAnthropicMessages, Provider: "minimax", BaseURL: "https://api.minimax.io/anthropic/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropic),
		Cost:             ai.ModelCost{Input: 0.8, Output: 3.1, CacheRead: 0.05}},
	{ID: "MiniMax-M4-Highspeed", Name: "MiniMax M4 Highspeed", API: ai.APIAnthropicMessages, Provider: "minimax", BaseURL: "https://api.minimax.io/anthropic/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropic),
		Cost:             ai.ModelCost{Input: 1.6, Output: 6.2, CacheRead: 0.1}},
	{ID: "MiniMax-M3.1-Flash", Name: "MiniMax M3.1 Flash", API: ai.APIAnthropicMessages, Provider: "minimax", BaseURL: "https://api.minimax.io/anthropic/v1",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 1000000, MaxTokens: 128000,
		ThinkingLevelMap: anthropicEffort(effortAnthropic),
		Cost:             ai.ModelCost{Input: 0.15, Output: 0.6, CacheRead: 0.015}},

	// 豆包 / Volc Ark (OpenAI-compatible)
	{ID: "doubao-seed-2-1-pro", Name: "Doubao Seed 2.1 Pro", API: ai.APIOpenAICompletions, Provider: "doubao", BaseURL: "https://ark.cn-beijing.volces.com/api/v3",
		Reasoning: true, Input: []string{"text"}, ContextWindow: 1024000, MaxTokens: 32768,
		Cost: ai.ModelCost{Input: 0.85, Output: 4.25}},

	// xAI Grok (OpenAI-compatible)
	{ID: "grok-4.7", Name: "Grok 4.7", API: ai.APIOpenAICompletions, Provider: "xai", BaseURL: "https://api.x.ai/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 500000, MaxTokens: 131072,
		ThinkingLevelMap: completionsEffort(effortBasic),
		Cost:             ai.ModelCost{Input: 2, Output: 6, CacheRead: 0.5}},
	{ID: "grok-4.3", Name: "Grok 4.3", API: ai.APIOpenAICompletions, Provider: "xai", BaseURL: "https://api.x.ai/v1",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 131072,
		ThinkingLevelMap: completionsEffort(effortBasic),
		Cost:             ai.ModelCost{Input: 1.25, Output: 2.5, CacheRead: 0.2}},

	// Google Gemini (OpenAI-compatible endpoint)
	{ID: "gemini-4-carbon", Name: "Gemini 4 Carbon", API: ai.APIOpenAICompletions, Provider: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 65536,
		Cost: ai.ModelCost{Input: 4, Output: 20, CacheRead: 0.2}},
	{ID: "gemini-4-neon", Name: "Gemini 4 Neon", API: ai.APIOpenAICompletions, Provider: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 65536,
		Cost: ai.ModelCost{Input: 3, Output: 15, CacheRead: 0.15}},
	{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash", API: ai.APIOpenAICompletions, Provider: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 1000000, MaxTokens: 65536,
		Cost: ai.ModelCost{Input: 0.75, Output: 3.75, CacheRead: 0.075}},

	// OpenRouter (OpenAI-compatible, any model)
	{ID: "auto", Name: "OpenRouter Auto", API: ai.APIOpenAICompletions, Provider: "openrouter", BaseURL: "https://openrouter.ai/api/v1",
		Input: []string{"text", "image"}, ContextWindow: 200000, MaxTokens: 8192,
		Cost: ai.ModelCost{}},
}

// offThinking 在档位映射上补 off 档补丁（thinking 开关型服务用）
func offThinking(m map[string]any) map[string]any {
	m["off"] = map[string]any{"thinking": map[string]any{"type": "disabled"}}
	return m
}

// qwen4EffortMap Qwen4 档位映射：off 档走 enable_thinking，其余走 reasoning_effort
func qwen4EffortMap() map[string]any {
	m := completionsEffort(effortLowHighXhigh)
	m["off"] = map[string]any{"enable_thinking": false}
	return m
}

// builtinProviders 内置 provider 目录（EnvKeys 供引导页展示环境变量名）。
// 远端 provider 一律 RequiresKey：无密钥时 Stream 即刻报 MissingAPIKeyError
// 指路设置/环境变量，而不是带空 key 硬打网关等 401/超时（local 免密除外）。
var builtinProviders = []*ai.Provider{
	{ID: "openai", Name: "OpenAI", BaseURL: "https://api.openai.com/v1", EnvKeys: ai.EnvKeysFor("openai"), RequiresKey: true},
	{ID: "anthropic", Name: "Anthropic", BaseURL: "https://api.anthropic.com/v1", EnvKeys: ai.EnvKeysFor("anthropic"), RequiresKey: true},
	{ID: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", EnvKeys: ai.EnvKeysFor("deepseek"), RequiresKey: true},
	{ID: "qwen", Name: "Qwen", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", EnvKeys: ai.EnvKeysFor("qwen"), RequiresKey: true},
	{ID: "moonshot", Name: "Moonshot", BaseURL: "https://api.moonshot.cn/v1", EnvKeys: ai.EnvKeysFor("moonshot"), RequiresKey: true},
	{ID: "zhipu", Name: "Zhipu", BaseURL: "https://open.bigmodel.cn/api/paas/v4", EnvKeys: ai.EnvKeysFor("zhipu"), RequiresKey: true},
	{ID: "zai", Name: "Z.ai", BaseURL: "https://api.z.ai/api/paas/v4", EnvKeys: ai.EnvKeysFor("zai"), RequiresKey: true},
	{ID: "minimax", Name: "MiniMax", BaseURL: "https://api.minimax.io/anthropic/v1", EnvKeys: []string{"MINIMAX_API_KEY"}, RequiresKey: true},
	{ID: "doubao", Name: "Doubao", BaseURL: "https://ark.cn-beijing.volces.com/api/v3", EnvKeys: []string{"ARK_API_KEY", "DOUBAO_API_KEY"}, RequiresKey: true},
	{ID: "xai", Name: "xAI", BaseURL: "https://api.x.ai/v1", EnvKeys: ai.EnvKeysFor("xai"), RequiresKey: true},
	{ID: "gemini", Name: "Gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", EnvKeys: []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}, RequiresKey: true},
	{ID: "openrouter", Name: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", EnvKeys: ai.EnvKeysFor("openrouter"), RequiresKey: true},
	{ID: "local", Name: "Local", RequiresKey: false},
}

// Models 返回内置模型目录快照
func Models() []*ai.Model {
	out := make([]*ai.Model, len(builtinModels))
	copy(out, builtinModels)
	return out
}

// Providers 返回内置 provider 目录快照（引导页/密钥面板数据源）
func Providers() []*ai.Provider {
	out := make([]*ai.Provider, len(builtinProviders))
	copy(out, builtinProviders)
	return out
}

// Register 把内置 provider 注册进 models
func Register(models *ai.Models) {
	for _, p := range builtinProviders {
		models.AddProvider(p)
	}
}

// RegisterAll 把内置目录整体装入模型注册表：先 provider 后模型
func RegisterAll(models *ai.Models) {
	Register(models)
	for _, m := range Models() {
		models.AddModel(m)
	}
}
