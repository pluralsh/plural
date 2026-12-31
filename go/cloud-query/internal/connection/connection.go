package connection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/samber/lo"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/cloud-query/cmd/args"
	"github.com/pluralsh/plural/go/cloud-query/internal/common"
	"github.com/pluralsh/plural/go/cloud-query/internal/config"
	"github.com/pluralsh/plural/go/cloud-query/internal/log"
	"github.com/pluralsh/plural/go/cloud-query/internal/proto/cloudquery"
)

const driverName = "postgres"

var defaultDataSource = common.DataSource(args.DatabaseHost(), args.DatabasePort(), args.DatabaseName(), args.DatabaseUser(), args.DatabasePassword())

var ErrReadOnlyConnection = errors.New("connection is read-only")

type Connection interface {
	Configure() error
	Schema(table string) ([]cloudquery.SchemaResult, error)
	Schemas(tables []string) ([]cloudquery.SchemaResult, error)
	Tables(table string) ([]string, error)
	Query(q string, args ...any) (columns []string, rows [][]any, err error)
	QueryWithContext(ctx context.Context, q string, args ...any) (columns []string, rows [][]any, err error)
	Exec(q string, args ...any) (sql.Result, error)
	Ping() error
	LoadedModules() ([][]any, error)
	Close() error
}

type connection struct {
	name     string
	config   *config.Configuration
	db       *sql.DB
	readOnly bool
}

func (in *connection) Configure() error {
	if in.readOnly {
		return ErrReadOnlyConnection
	}

	q, err := in.config.Query(in.name)
	if err != nil {
		return fmt.Errorf("failed to get config query for provider %s: %w", in.provider(), err)
	}

	_, err = in.db.Exec(q)
	if err != nil {
		return fmt.Errorf("failed to configure provider %s: %w", in.provider(), err)
	}

	klog.V(log.LogLevelDebug).InfoS("configured provider", "provider", in.provider(), "query", q)
	return nil
}

func (in *connection) Close() error {
	if in.config == nil {
		return in.db.Close()
	}

	if err := in.config.Cleanup(in.name); err != nil {
		return fmt.Errorf("failed to cleanup configuration for provider %s: %w", in.provider(), err)
	}

	return in.db.Close()
}

func (in *connection) provider() config.Provider {
	return lo.Ternary(in.config == nil, config.ProviderUnknown, in.config.Provider())
}

func NewConnection(name, dataSource string, config *config.Configuration) (Connection, error) {
	return newConnection(name, dataSource, config, false)
}

func NewReadOnlyConnection(name, dataSource string, config *config.Configuration) (Connection, error) {
	return newConnection(name, dataSource, config, true)
}

func newConnection(name, dataSource string, config *config.Configuration, readOnly bool) (Connection, error) {
	db, err := sql.Open(driverName, lo.Ternary(lo.IsEmpty(dataSource), defaultDataSource, dataSource))
	if err != nil {
		return nil, err
	}

	return &connection{name: name, db: db, config: config, readOnly: readOnly}, nil
}
