//go:build !mesh

package app

import (
	"github.com/Cheivin/doge-agent/app/internal/mesh"
	"github.com/Cheivin/doge-agent/app/internal/web"
	"github.com/Cheivin/doge-agent/components/uploads"
	"github.com/Cheivin/doge-agent/harness"
	"github.com/Cheivin/doge-agent/lib/loop/agent"
)

// newMesh returns no mesh: this binary was built without -tags mesh.
func newMesh(mesh.Options) (mesh.Mesh, []*agent.AgentTool) {
	return nil, nil
}

// attachMeshCollab is a no-op without the mesh build.
func attachMeshCollab(mesh.Mesh, *harness.AgentSession, []*agent.AgentTool, *uploads.Store) web.MeshView {
	return nil
}
