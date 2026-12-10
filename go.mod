module github.com/rastrear2/selapay-cli

go 1.26.0

require (
	github.com/rastrear2/selapay-sdk-go v0.0.0
	golang.org/x/term v0.49.0
)

require (
	github.com/apapsch/go-jsonmerge/v2 v2.0.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/oapi-codegen/runtime v1.10.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
)

replace github.com/rastrear2/selapay-sdk-go => ./sdk
