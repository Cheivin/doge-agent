module github.com/Cheivin/doge-agent/automation

go 1.26.1

require (
	github.com/Cheivin/doge-agent/agent v0.0.0
	github.com/Cheivin/doge-agent/ai v0.0.0
	github.com/Cheivin/doge-agent/harness v0.0.0
	github.com/Cheivin/doge-agent/logx v0.0.0
	github.com/Cheivin/doge-agent/models v0.0.0
	github.com/Cheivin/doge-agent/session v0.0.0
	github.com/Cheivin/doge-agent/tools v0.0.0
)

require (
	github.com/Cheivin/doge-agent/catalog v0.0.0 // indirect
	github.com/Cheivin/doge-agent/compaction v0.0.0 // indirect
	github.com/Cheivin/doge-agent/permissions v0.0.0 // indirect
	github.com/Cheivin/doge-agent/prompts v0.0.0 // indirect
	github.com/Cheivin/doge-agent/skills v0.0.0 // indirect
	github.com/Cheivin/doge-agent/uploads v0.0.0 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/text v0.14.0 // indirect
)

replace github.com/Cheivin/doge-agent/agent => ../agent

replace github.com/Cheivin/doge-agent/ai => ../ai

replace github.com/Cheivin/doge-agent/catalog => ../catalog

replace github.com/Cheivin/doge-agent/compaction => ../compaction

replace github.com/Cheivin/doge-agent/harness => ../harness

replace github.com/Cheivin/doge-agent/logx => ../logx

replace github.com/Cheivin/doge-agent/models => ../models

replace github.com/Cheivin/doge-agent/permissions => ../permissions

replace github.com/Cheivin/doge-agent/prompts => ../prompts

replace github.com/Cheivin/doge-agent/session => ../session

replace github.com/Cheivin/doge-agent/skills => ../skills

replace github.com/Cheivin/doge-agent/tools => ../tools

replace github.com/Cheivin/doge-agent/uploads => ../uploads
