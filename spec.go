// Package wonky embeds the OpenAPI contract that this service is generated
// from, so the running binary can always serve the exact spec it implements.
package wonky

import _ "embed"

// OpenAPISpec is the contents of openapi.yaml.
//
//go:embed openapi.yaml
var OpenAPISpec []byte
