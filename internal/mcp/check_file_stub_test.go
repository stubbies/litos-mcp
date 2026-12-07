//go:build !treesitter

package mcp_test

import (
	"context"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCP_CheckFileOmittedWithoutTreesitter(t *testing.T) {
	ctx, session, cleanup := setupTestServer(t)
	defer cleanup()

	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name == "check_file" {
			t.Fatal("check_file should be omitted from tools/list without treesitter")
		}
	}

	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "check_file",
		Arguments: map[string]any{
			"file_path": "main.go",
		},
	})
	if err != nil {
		// Unknown tool may surface as an RPC error depending on SDK version.
		return
	}
	if res != nil && !res.IsError {
		t.Fatal("expected error when calling unregistered check_file")
	}
}
