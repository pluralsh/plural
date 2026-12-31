package events

import (
	"strings"

	console "github.com/pluralsh/plural/go/client"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
	"k8s.io/klog/v2"
)

var messageBuilder strings.Builder

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

func (r Role) Attributes() console.AiRole {
	switch r {
	case RoleAssistant:
		return console.AiRoleAssistant
	case RoleUser:
		return console.AiRoleUser
	default:
		return console.AiRoleSystem
	}
}

type MessageEvent struct {
	EventBase
	Role    Role   `json:"role"`
	Content string `json:"content"`
	Delta   *bool  `json:"delta,omitempty"`
}

func (e *MessageEvent) Validate() bool {
	return e.Type == EventTypeMessage && e.Content != "" && e.Delta != nil && *e.Delta
}

func (e *MessageEvent) Process(_ v1.MessageCallback) {
	messageBuilder.WriteString(e.Content)
	klog.V(log.LogLevelDebug).Infof("appended message delta: %s", e.Content)
}
