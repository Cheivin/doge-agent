// 只用循环内核：一个 Agent、一个工具、一个 StreamFn，不碰文件系统。
package main

import (
	"context"
	"fmt"

	"github.com/Cheivin/doge-agent/agent"
	"github.com/Cheivin/doge-agent/ai"
	"github.com/Cheivin/doge-agent/examples/internal/fake"
)

func main() {
	echo := &agent.AgentTool{
		Name:        "echo",
		Description: "echo text back",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
		},
		Execute: func(id string, params map[string]any, ctx context.Context, onUpdate agent.AgentToolUpdateCallback) (*agent.AgentToolResult, error) {
			return &agent.AgentToolResult{Content: []ai.ContentBlock{ai.TextBlock(fmt.Sprint(params["text"]))}}, nil
		},
	}

	a := agent.NewAgent(agent.AgentOptions{
		Model:    &ai.Model{ID: "fake", API: ai.APIOpenAICompletions, Provider: "demo"},
		StreamFn: fake.Stream("loop-only: hello from the kernel"),
		Tools:    []*agent.AgentTool{echo},
	})
	unsub := a.Subscribe(func(ev agent.AgentEvent) error {
		if ev.Type == agent.EventToolExecutionStart {
			fmt.Println("tool call:", ev.ToolName)
		}
		return nil
	})
	defer unsub()

	if err := a.Prompt("hi"); err != nil {
		panic(err)
	}
	a.WaitForIdle()
	fmt.Println("reply:", fake.LastAssistantText(a.State().Messages))
}
