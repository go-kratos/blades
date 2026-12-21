module github.com/go-kratos/blades/contrib/otel

go 1.25.0

require (
	github.com/go-kratos/blades v0.0.0-20251104140906-5d72b556bf96
	go.opentelemetry.io/otel v1.38.0
	go.opentelemetry.io/otel/trace v1.38.0
)

require (
	github.com/go-kratos/feature v0.0.0-20230724160043-79ea0633def6 // indirect
	github.com/go-logr/logr v1.4.3 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/google/jsonschema-go v0.3.0 // indirect
	go.opentelemetry.io/auto/sdk v1.1.0 // indirect
	go.opentelemetry.io/otel/metric v1.38.0 // indirect
)

replace github.com/go-kratos/blades => ../..
