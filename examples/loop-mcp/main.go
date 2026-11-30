// 循环 + MCP：MCP manager 产出的工具直接挂到 Agent 上（无 server 时为空）。
package main

import (
	"fmt"
	"os"

	"github.com/Cheivin/doge-agent/examples/internal/fake"
	"github.com/Cheivin/doge-agent/lib/loop/agent"
	"github.com/Cheivin/doge-agent/lib/loop/ai"
	"github.com/Cheivin/doge-agent/lib/mcp"
)

func main() {
	dir, err := os.MkdirTemp("", "loop-mcp-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	mgr := mcp.New(mcp.Options{AgentDir: dir, Cwd: dir})
	if err := mgr.Discover(); err != nil {
		fmt.Println("mcp discover:", err)
	}
	tools := mgr.BuildTools()

	a := agent.NewAgent(agent.AgentOptions{
		Model:    &ai.Model{ID: "fake", API: ai.APIOpenAICompletions, Provider: "demo"},
		StreamFn: fake.Stream("loop-mcp: composed with MCP"),
		Tools:    tools,
	})
	if err := a.Prompt("hi"); err != nil {
		panic(err)
	}
	a.WaitForIdle()
	fmt.Println("mcp tools:", len(tools))
	fmt.Println("reply:", fake.LastAssistantText(a.State().Messages))
}
