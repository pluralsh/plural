package events

import (
	"encoding/json"

	console "github.com/pluralsh/plural/go/client"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
	"github.com/samber/lo"
	"k8s.io/klog/v2"
)

type ToolStatus string

const (
	ToolStatusSuccess ToolStatus = "success"
	ToolStatusError   ToolStatus = "error"
)

func (s ToolStatus) Attributes() *console.AgentMessageToolState {
	switch s {
	case ToolStatusSuccess:
		return lo.ToPtr(console.AgentMessageToolStateCompleted)
	case ToolStatusError:
		return lo.ToPtr(console.AgentMessageToolStateError)
	default:
		return lo.ToPtr(console.AgentMessageToolStatePending)
	}
}

type ToolResultEvent struct {
	EventBase
	ToolID string           `json:"tool_id"`
	Status ToolStatus       `json:"status"`
	Output *string          `json:"output,omitempty"`
	Error  *ToolResultError `json:"error,omitempty"`
}

func (e *ToolResultEvent) Validate() bool {
	return e.Type == EventTypeToolResult && e.ToolID != ""
}

func (e *ToolResultEvent) Process(onMessage v1.MessageCallback) {
	onMessage(e.Attributes(), e.ToolID)
	klog.V(log.LogLevelDebug).Infof("processed tool result event for %s", e.ToolID)
}

func (e *ToolResultEvent) Attributes() *console.AgentMessageAttributes {
	// Always set output so empty/missing results clear the "running..." placeholder on update.
	output := lo.FromPtr(e.Output)
	if output == "" && e.Error != nil {
		output = e.Error.Message
	}
	attrs := &console.AgentMessageAttributes{
		Message: "Called tool",
		Role:    console.AiRoleAssistant,
		Metadata: &console.AgentMessageMetadataAttributes{
			Tool: &console.AgentMessageToolAttributes{
				Name:   lo.ToPtr(e.ToolID),
				State:  e.Status.Attributes(),
				Output: lo.ToPtr(output),
			},
		},
	}

	if toolUse, ok := toolUseCache.Get(e.ToolID); ok {
		attrs.Metadata.Tool.Name = lo.ToPtr(toolUse.ToolName)

		input, err := json.Marshal(toolUse.Parameters)
		if err != nil {
			return attrs
		}

		attrs.Metadata.Tool.Input = lo.ToPtr(string(input))
	}

	return attrs
}

type ToolResultError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}
