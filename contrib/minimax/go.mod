module github.com/go-kratos/blades/contrib/minimax

go 1.25.0

require (
	github.com/go-kratos/blades v0.6.1-0.20261117055807-968a7e410fc7
	github.com/go-kratos/blades/contrib/anthropic v0.3.1-0.20261117055807-968a7e410fc7
	github.com/go-kratos/blades/contrib/openai v0.3.1-0.20261117055807-968a7e410fc7
)

require (
	github.com/anthropics/anthropic-sdk-go v1.43.0 // indirect
	github.com/bahlo/generic-list-go v0.2.0 // indirect
	github.com/buger/jsonparser v1.1.2 // indirect
	github.com/google/jsonschema-go v0.4.2 // indirect
	github.com/invopop/jsonschema v0.13.0 // indirect
	github.com/mailru/easyjson v0.7.7 // indirect
	github.com/openai/openai-go/v3 v3.8.1 // indirect
	github.com/standard-webhooks/standard-webhooks/libraries v0.0.1 // indirect
	github.com/tidwall/gjson v1.19.0 // indirect
	github.com/tidwall/match v1.2.0 // indirect
	github.com/tidwall/pretty v1.2.1 // indirect
	github.com/tidwall/sjson v1.2.5 // indirect
	github.com/wk8/go-ordered-map/v2 v2.1.8 // indirect
	golang.org/x/sync v0.18.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace (
	github.com/go-kratos/blades => ../../
	github.com/go-kratos/blades/contrib/anthropic => ../anthropic
	github.com/go-kratos/blades/contrib/openai => ../openai
)
