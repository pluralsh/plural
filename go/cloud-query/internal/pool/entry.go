package pool

import (
	"time"

	"github.com/pluralsh/plural/go/cloud-query/internal/connection"
)

type entry struct {
	uuid       string
	connection connection.Connection
	ping       time.Time
}

func (l *entry) alive(ttl time.Duration) bool {
	return l.ping.After(time.Now().Add(-ttl))
}
