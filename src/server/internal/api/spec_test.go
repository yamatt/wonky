package api_test

import (
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	wonky "github.com/yamatt/wonky"
)

// loadSpec parses openapi.yaml itself, rather than the copy oapi-codegen
// embeds: the generated one is pruned of operations that are routed by hand.
func loadSpec(t *testing.T) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	spec, err := loader.LoadFromData(wonky.OpenAPISpec)
	if err != nil {
		t.Fatalf("parsing openapi.yaml: %v", err)
	}
	return spec
}

// TestSpecIsValid guards the contract itself: the spec is the source of truth
// for the Go server and the TypeScript client, so a broken one is a broken
// build rather than a surprise at generation time.
func TestSpecIsValid(t *testing.T) {
	spec := loadSpec(t)
	if err := spec.Validate(t.Context()); err != nil {
		t.Fatalf("openapi.yaml is not valid: %v", err)
	}
}

// TestSpecCoversThePhaseOneSurface fails if an endpoint the plan calls for is
// dropped from the contract.
func TestSpecCoversThePhaseOneSurface(t *testing.T) {
	spec := loadSpec(t)

	want := map[string][]string{
		"/api/bookmarks":      {"GET", "POST"},
		"/api/bookmarks/{id}": {"GET", "PATCH", "DELETE"},
		"/api/me":             {"GET"},
		"/api/federation":     {"GET"},
		"/api/site":           {"GET"},
		"/auth/login":         {"GET"},
		"/auth/callback":      {"GET"},
		"/auth/logout":        {"POST"},
		"/feed.xml":           {"GET"},
		"/bookmarks.gmi":      {"GET"},
		"/media/{id}.webp":    {"GET"},
		"/api/openapi.yaml":   {"GET"},
		"/health":             {"GET"},
	}

	for path, methods := range want {
		item := spec.Paths.Find(path)
		if item == nil {
			t.Errorf("the contract has no path %s", path)
			continue
		}
		for _, method := range methods {
			if item.GetOperation(method) == nil {
				t.Errorf("the contract has no %s %s", method, path)
			}
		}
	}
}

// TestWritesAreSecured checks that every mutating operation declares the
// session security scheme, so the contract and the middleware agree.
func TestWritesAreSecured(t *testing.T) {
	spec := loadSpec(t)

	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			switch method {
			case "POST", "PATCH", "PUT", "DELETE":
			default:
				continue
			}
			// Signing out is deliberately open: it only clears a cookie.
			if path == "/auth/logout" {
				continue
			}
			if op.Security == nil || len(*op.Security) == 0 {
				t.Errorf("%s %s does not declare a security requirement", method, path)
			}
		}
	}
}
