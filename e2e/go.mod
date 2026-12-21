module github.com/albertocavalcante/go-bzlmod/e2e

go 1.26.0

require (
	github.com/albertocavalcante/go-bzlmod v0.0.0
	github.com/albertocavalcante/starlark-go-bazel v0.1.1-0.20261221224733-c897fca6df49
)

require (
	github.com/albertocavalcante/go-bzlmod-ast v0.0.0-20261124042307-d6523571459d // indirect
	go.starlark.net v0.0.0-20260102030733-3fee463870c9 // indirect
	golang.org/x/sys v0.0.0-20220715151400-c0bba94af5f8 // indirect
)

replace github.com/albertocavalcante/go-bzlmod => ..
