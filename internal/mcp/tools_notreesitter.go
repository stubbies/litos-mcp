//go:build !treesitter

package mcp

import (
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerCheckFileTool(_ *mcpsdk.Server, _ *toolEnv) {
	// check_file is omitted from tools/list on pure-Go builds to save Turn-1 schema tokens.
}
