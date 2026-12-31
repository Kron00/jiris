// Package contract holds the contract, so that the program can make its tools from it.
package contract

import _ "embed"

//go:embed openapi.yaml
var YAML []byte
