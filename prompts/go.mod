module github.com/Cheivin/doge-agent/prompts

go 1.26.1

require (
	github.com/Cheivin/doge-agent/agent v0.0.0
	github.com/Cheivin/doge-agent/skills v0.0.0
)

require (
	github.com/Cheivin/doge-agent/ai v0.0.0 // indirect
	github.com/Cheivin/doge-agent/logx v0.0.0 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/text v0.14.0 // indirect
)

replace github.com/Cheivin/doge-agent/agent => ../agent

replace github.com/Cheivin/doge-agent/ai => ../ai

replace github.com/Cheivin/doge-agent/logx => ../logx

replace github.com/Cheivin/doge-agent/skills => ../skills
