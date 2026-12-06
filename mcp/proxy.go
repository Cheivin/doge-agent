package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Cheivin/doge-agent/lib/loop/agent"
	"github.com/Cheivin/doge-agent/lib/loop/ai"
)

// proxyTool 生成 mcp 代理工具：模型通过一个工具按需 search → describe → call，
// 不把成百上千个 MCP 工具 schema 塞进 system prompt（约 200 tokens 固定成本）。
func proxyTool(m *Manager) *agent.AgentTool {
	return &agent.AgentTool{
		Name:        "mcp",
		Label:       "MCP",
		Description: "Manage and call external MCP (Model Context Protocol) server tools. action=search finds tools by keyword; describe shows a tool's parameter schema; call executes a tool (tool takes the full server__tool name); status shows server state; connect/reconnect connects or reconnects servers. search/describe/status work from the disk cache even while servers are disconnected.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type": "string",
					"enum": []string{"search", "describe", "call", "status", "connect", "reconnect"},
				},
				"query":  map[string]any{"type": "string", "description": "search keyword, weighted across tool name, server and description"},
				"server": map[string]any{"type": "string", "description": "server name filter (the server__tool prefix for call)"},
				"tool":   map[string]any{"type": "string", "description": "full tool name server__tool"},
				"args":   map[string]any{"description": "tool arguments object for call"},
				"limit":  map[string]any{"type": "integer", "description": "search result count (default 12)"},
				"offset": map[string]any{"type": "integer", "description": "search pagination offset (default 0)"},
			},
			"required": []string{"action"},
		},
		PrepareArguments: func(args any) (map[string]any, error) {
			params, ok := args.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("mcp: arguments must be an object")
			}
			// args 允许传 JSON 字符串（模型有时会这么写）
			if raw, ok := params["args"].(string); ok {
				var decoded any
				if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
					return nil, fmt.Errorf("mcp: args JSON invalid: %v", err)
				}
				params["args"] = decoded
			}
			return params, nil
		},
		Execute: func(toolCallID string, params map[string]any, ctx context.Context, onUpdate agent.AgentToolUpdateCallback) (*agent.AgentToolResult, error) {
			action, _ := params["action"].(string)
			switch action {
			case "search":
				return textResult(m.searchText(queryOf(params), serverOf(params), intOf(params, "limit", 12), intOf(params, "offset", 0))), nil
			case "describe":
				return textResult(m.describeText(serverOf(params), toolOf(params))), nil
			case "call":
				server, tool, err := m.splitToolName(toolOf(params))
				if err != nil {
					return textResult("error: " + err.Error()), nil
				}
				if ok, reason := m.approved(server, tool); !ok {
					return textResult("tool " + m.toolFullName(server, tool) + " requires approval: " + reason + " (the mcp proxy allowed it but the inner approval rejected it; update the approveTools config and retry)"), nil
				}
				out, err := m.callTool(server, tool, params["args"])
				if err != nil {
					return textResult("error: " + err.Error()), nil
				}
				return textResult(out), nil
			case "status":
				return textResult(m.statusText()), nil
			case "connect", "reconnect":
				return textResult(m.connectText(serverOf(params))), nil
			default:
				return textResult("error: unknown action " + action + " (search|describe|call|status|connect|reconnect)"), nil
			}
		},
	}
}

// textResult 文本工具结果
func textResult(text string) *agent.AgentToolResult {
	return &agent.AgentToolResult{Content: []ai.ContentBlock{ai.TextBlock(text)}}
}

func queryOf(p map[string]any) string {
	s, _ := p["query"].(string)
	return s
}

func serverOf(p map[string]any) string {
	s, _ := p["server"].(string)
	return s
}

func toolOf(p map[string]any) string {
	s, _ := p["tool"].(string)
	return s
}

func intOf(p map[string]any, key string, def int) int {
	if v, ok := p[key].(float64); ok {
		return int(v)
	}
	return def
}
