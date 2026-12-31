package acp

import (
	"encoding/json"
	"fmt"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	console "github.com/pluralsh/plural/go/client"
)

const runningToolOutput = "running..."

type toolCall struct {
	id     string
	name   string
	title  string
	kind   acpsdk.ToolKind
	input  string
	output string
	state  console.AgentMessageToolState
}

type toolOutputValue struct {
	text  string
	delta bool
}

func (call *toolCall) addOutput(output string) {
	if output == "" || output == call.output {
		return
	}
	call.output = output
}

func (call *toolCall) appendOutput(output string) {
	if output != "" {
		call.output += output
	}
}

func (*toolCall) formatValue(value any) string {
	if value == nil {
		return ""
	}
	if stringValue, ok := value.(string); ok {
		return stringValue
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(encoded)
}

func (call *toolCall) contentOutput(content []acpsdk.ToolCallContent) string {
	var builder strings.Builder
	for _, item := range content {
		switch {
		case item.Content != nil:
			if item.Content.Content.Text != nil {
				builder.WriteString(item.Content.Content.Text.Text)
			}
		case item.Diff != nil:
			builder.WriteString(item.Diff.NewText)
		case item.Terminal != nil:
			builder.WriteString(item.Terminal.TerminalId)
		}
	}
	return builder.String()
}

func (call *toolCall) toolOutput(content []acpsdk.ToolCallContent, meta map[string]any, rawOutput any) toolOutputValue {
	if output, delta, ok := terminalOutput(meta); ok {
		return toolOutputValue{text: output, delta: delta}
	}
	output := call.contentOutput(content)
	if output == "" && rawOutput != nil {
		if formatted, ok := formattedRawOutput(rawOutput); ok {
			return toolOutputValue{text: formatted}
		}
		output = call.formatValue(rawOutput)
	}
	return toolOutputValue{text: output}
}

func terminalOutput(meta map[string]any) (string, bool, bool) {
	for _, candidate := range []struct {
		name  string
		delta bool
	}{
		{name: "terminal_output_delta", delta: true},
		{name: "terminal_output"},
	} {
		envelope, ok := meta[candidate.name].(map[string]any)
		if !ok {
			continue
		}
		data, ok := envelope["data"].(string)
		if ok {
			return data, candidate.delta, true
		}
	}
	return "", false, false
}

func formattedRawOutput(rawOutput any) (string, bool) {
	envelope, ok := rawOutput.(map[string]any)
	if !ok {
		return "", false
	}
	formatted, ok := envelope["formatted_output"].(string)
	return formatted, ok
}

type toolUpdateEvents struct {
	message      *console.AgentMessageAttributes
	output       string
	streamOutput bool
	terminal     bool
}

func (call *toolCall) message() *console.AgentMessageAttributes {
	name := call.name
	output := call.output
	state := call.state
	if output == "" && (call.state == console.AgentMessageToolStateRunning || call.state == console.AgentMessageToolStatePending) {
		output = runningToolOutput
	}
	message := &console.AgentMessageAttributes{
		Role:    console.AiRoleAssistant,
		Message: "Called tool",
		Metadata: &console.AgentMessageMetadataAttributes{
			Tool: &console.AgentMessageToolAttributes{
				Name: new(name), State: &state, Output: new(output),
			},
		},
	}
	if call.input != "" {
		message.Metadata.Tool.Input = new(call.input)
	}
	return message
}

func (call *toolCall) setName(title string, kind acpsdk.ToolKind) {
	call.title = title
	call.kind = kind
	call.name = call.displayName()
}

func (call *toolCall) displayName() string {
	switch {
	case call.title != "":
		return call.title
	case call.kind != "":
		return string(call.kind)
	default:
		return "tool"
	}
}

func (call *toolCall) updateMetadata(update *acpsdk.SessionToolCallUpdate) bool {
	changed := false
	if update.Title != nil {
		call.title = *update.Title
	}
	if update.Kind != nil {
		call.kind = *update.Kind
	}
	name := call.displayName()
	if call.name != name {
		call.name = name
		changed = true
	}
	if update.RawInput != nil {
		input := call.formatValue(update.RawInput)
		if call.input != input {
			call.input = input
			changed = true
		}
	}
	return changed
}

func (call *toolCall) updateStatus(status *acpsdk.ToolCallStatus) (bool, bool, error) {
	state, terminal, err := call.status(status)
	if err != nil || status == nil {
		return terminal, false, err
	}
	changed := call.state != state
	if changed {
		call.state = state
	}
	return terminal, changed, nil
}

func (*toolCall) status(status *acpsdk.ToolCallStatus) (console.AgentMessageToolState, bool, error) {
	if status == nil {
		return "", false, nil
	}
	var state console.AgentMessageToolState
	switch *status {
	case acpsdk.ToolCallStatusPending:
		state = console.AgentMessageToolStatePending
	case acpsdk.ToolCallStatusInProgress, "":
		state = console.AgentMessageToolStateRunning
	case acpsdk.ToolCallStatusCompleted:
		state = console.AgentMessageToolStateCompleted
	case acpsdk.ToolCallStatusFailed:
		state = console.AgentMessageToolStateError
	default:
		return "", false, fmt.Errorf("acp tool call has unknown status %q", *status)
	}
	terminal := state == console.AgentMessageToolStateCompleted || state == console.AgentMessageToolStateError
	return state, terminal, nil
}

func (call *toolCall) isTerminal() bool {
	return call.state == console.AgentMessageToolStateCompleted || call.state == console.AgentMessageToolStateError
}
