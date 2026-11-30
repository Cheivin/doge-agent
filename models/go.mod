module github.com/Cheivin/doge-agent/models

go 1.26.1

require (
	github.com/Cheivin/doge-agent/ai v0.0.0
	github.com/Cheivin/doge-agent/catalog v0.0.0
	github.com/Cheivin/doge-agent/logx v0.0.0
)

require (
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/text v0.14.0 // indirect
)

replace github.com/Cheivin/doge-agent/ai => ../ai

replace github.com/Cheivin/doge-agent/catalog => ../catalog

replace github.com/Cheivin/doge-agent/logx => ../logx
