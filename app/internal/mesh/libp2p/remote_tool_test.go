//go:build mesh

package libp2p

import (
	"strings"
	"testing"
)

// TestRemoteAgentToolPromptSnippet remote_agent 自带协作提示词，宿主无需在
// 提示词组装处特判工具名。
func TestRemoteAgentToolPromptSnippet(t *testing.T) {
	tool := RemoteAgentTool(nil, nil, nil)
	for _, want := range []string{"Mesh collaboration", "remote_agent", "shell or CLI command for dispatching remote tasks"} {
		if !strings.Contains(tool.PromptSnippet, want) {
			t.Fatalf("PromptSnippet missing %q", want)
		}
	}
}
