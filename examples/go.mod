module github.com/Cheivin/doge-agent/examples

go 1.26.1

require (
	github.com/Cheivin/agentkit v0.1.0
	github.com/Cheivin/doge-agent v0.0.0
	github.com/Cheivin/doge-agent/mcp v0.0.0
)

require (
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/modelcontextprotocol/go-sdk v1.7.0 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.2 // indirect
	github.com/segmentio/asm v1.1.3 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	golang.org/x/oauth2 v0.35.0 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/text v0.40.0 // indirect
	golang.org/x/time v0.15.0 // indirect
)

replace github.com/Cheivin/agentkit => ../../agentkit

replace github.com/Cheivin/doge-agent => ../

replace github.com/Cheivin/doge-agent/mcp => ../mcp
