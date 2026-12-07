//go:build treesitter

package mcp

import (
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerCheckFileTool(server *mcpsdk.Server, env *toolEnv) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "check_file",
		Description: checkFileToolDescription,
		InputSchema: inputSchemaFor[checkFileInput](),
	}, env.handleCheckFile)
}
