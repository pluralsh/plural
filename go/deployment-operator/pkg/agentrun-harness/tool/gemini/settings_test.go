package gemini

import (
	"encoding/json"
	"testing"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/mcp"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
)

//nolint:gocyclo
func TestSettingsTemplate_GenerateAndVerifyContents(t *testing.T) {
	baseInput := &ConfigTemplateInput{
		Model:         ModelGemini31FlashLite,
		RepositoryDir: "/repo",
		AgentRunID:    "run-123",
	}

	t.Run("plural MCP server uses in-pod remote URL", func(t *testing.T) {
		input := *baseInput
		input.AgentRunMode = console.AgentRunModeWrite

		_, content, err := settings(&input)
		if err != nil {
			t.Fatalf("settings() failed: %v", err)
		}

		var out map[string]any
		if err := json.Unmarshal([]byte(content), &out); err != nil {
			t.Fatalf("generated content is not valid JSON: %v", err)
		}

		mcpServers, ok := out["mcpServers"].(map[string]any)
		if !ok {
			t.Fatal("mcpServers missing or not an object")
		}
		plural, ok := mcpServers["plural"].(map[string]any)
		if !ok {
			t.Fatal("mcpServers.plural missing or not an object")
		}

		url, ok := plural["url"].(string)
		if !ok {
			t.Fatal("mcpServers.plural.url missing or not a string")
		}
		if url != "http://127.0.0.1:8080/mcp" {
			t.Errorf("expected mcpServers.plural.url=http://127.0.0.1:8080/mcp, got %q", url)
		}
	})

	t.Run("codebase memory MCP server uses local stdio command", func(t *testing.T) {
		input := *baseInput
		input.AgentRunMode = console.AgentRunModeWrite

		_, content, err := settings(&input)
		if err != nil {
			t.Fatalf("settings() failed: %v", err)
		}

		var out map[string]any
		if err := json.Unmarshal([]byte(content), &out); err != nil {
			t.Fatalf("generated content is not valid JSON: %v", err)
		}

		mcpServers := out["mcpServers"].(map[string]any)
		codebaseMemory := mcpServers[common.CodebaseMemoryMCPServerName].(map[string]any)
		if codebaseMemory["command"] != common.CodebaseMemoryMCPCommand {
			t.Fatalf("expected command %q, got %v", common.CodebaseMemoryMCPCommand, codebaseMemory["command"])
		}
		env := codebaseMemory["env"].(map[string]any)
		if env[common.CodebaseMemoryCacheEnv] != common.CodebaseMemoryCacheDir {
			t.Fatalf("expected %s=%s, got %v", common.CodebaseMemoryCacheEnv, common.CodebaseMemoryCacheDir, env[common.CodebaseMemoryCacheEnv])
		}
	})

	t.Run("coreTools differ by mode", func(t *testing.T) {
		writeInput := *baseInput
		writeInput.AgentRunMode = console.AgentRunModeWrite
		_, writeContent, err := settings(&writeInput)
		if err != nil {
			t.Fatalf("settings() WRITE failed: %v", err)
		}

		analyzeInput := *baseInput
		analyzeInput.AgentRunMode = console.AgentRunModeAnalyze
		_, analyzeContent, err := settings(&analyzeInput)
		if err != nil {
			t.Fatalf("settings() ANALYZE failed: %v", err)
		}

		reviewInput := *baseInput
		reviewInput.AgentRunMode = console.AgentRunModeReview
		_, reviewContent, err := settings(&reviewInput)
		if err != nil {
			t.Fatalf("settings() REVIEW failed: %v", err)
		}

		var writeOut, analyzeOut, reviewOut map[string]any
		if err := json.Unmarshal([]byte(writeContent), &writeOut); err != nil {
			t.Fatalf("WRITE content not valid JSON: %v", err)
		}
		if err := json.Unmarshal([]byte(analyzeContent), &analyzeOut); err != nil {
			t.Fatalf("ANALYZE content not valid JSON: %v", err)
		}
		if err := json.Unmarshal([]byte(reviewContent), &reviewOut); err != nil {
			t.Fatalf("REVIEW content not valid JSON: %v", err)
		}

		writeCoreTools, _ := writeOut["coreTools"].([]any)
		analyzeCoreTools, _ := analyzeOut["coreTools"].([]any)
		reviewCoreTools, _ := reviewOut["coreTools"].([]any)

		hasWriteFile := false
		for _, t := range writeCoreTools {
			if s, ok := t.(string); ok && s == "WriteFileTool" {
				hasWriteFile = true
				break
			}
		}
		if !hasWriteFile {
			t.Error("WRITE mode coreTools should include WriteFileTool")
		}

		hasWriteInAnalyze := false
		for _, t := range analyzeCoreTools {
			if s, ok := t.(string); ok && (s == "WriteFileTool" || s == "EditTool") {
				hasWriteInAnalyze = true
				break
			}
		}
		if hasWriteInAnalyze {
			t.Error("ANALYZE mode coreTools should not include WriteFileTool or EditTool")
		}
		for _, tool := range reviewCoreTools {
			if tool == "WriteFileTool" || tool == "EditTool" {
				t.Error("REVIEW mode coreTools should not include WriteFileTool or EditTool")
			}
		}
	})

}

func TestSettingsTemplate_ExternalMCPServer(t *testing.T) {
	t.Setenv(mcp.EnvServers, `[{"name":"linear","url":"https://mcp.linear.app/mcp","allowedTools":["list_issues"],"headers":{"Authorization":"Bearer secret"}}]`)

	input := &ConfigTemplateInput{
		Model:         ModelGemini31FlashLite,
		RepositoryDir: "/repo",
		AgentRunID:    "run-123",
		AgentRunMode:  console.AgentRunModeWrite,
	}
	_, content, err := settings(input)
	if err != nil {
		t.Fatalf("settings() failed: %v", err)
	}

	var out map[string]any
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		t.Fatalf("generated content is not valid JSON: %v", err)
	}
	linear := out["mcpServers"].(map[string]any)["linear"].(map[string]any)
	if linear["httpUrl"] != "https://mcp.linear.app/mcp" {
		t.Fatalf("httpUrl = %v", linear["httpUrl"])
	}
	headers := linear["headers"].(map[string]any)
	if headers["Authorization"] != "Bearer secret" {
		t.Fatalf("headers = %#v", headers)
	}
	includeTools := linear["includeTools"].([]any)
	if len(includeTools) != 1 || includeTools[0] != "list_issues" {
		t.Fatalf("includeTools = %#v", includeTools)
	}
}
