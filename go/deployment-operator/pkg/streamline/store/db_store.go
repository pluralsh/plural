package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/polly/containers"
	"github.com/samber/lo"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	"github.com/pluralsh/plural/go/deployment-operator/internal/utils"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/streamline/api"
	smcommon "github.com/pluralsh/plural/go/deployment-operator/pkg/streamline/common"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/streamline/insights"
)

const (
	// defaultStorage defines the default storage mode.
	defaultStorage = api.StorageMemory

	// defaultPoolSize defines the default maximum number of concurrent database connections.
	defaultPoolSize = 10

	defaultQueryTimeout = 10 * time.Second

	// schemaVersion is stored in the database as PRAGMA user_version. Bump it whenever the component table changes
	// or the meaning of a stored column does: version 3 changed what the stored criticality stands for, core
	// components start at 60 and apps are capped below HIGH. Version 4 added the last successful run of a CronJob.
	schemaVersion = 4
)

// Option represents a function that configures the database store.
type Option func(store *DatabaseStore)

// WithPoolSize sets the maximum number of concurrent connections in the pool.
func WithPoolSize(size int) Option {
	return func(in *DatabaseStore) {
		in.poolSize = size
	}
}

// WithStorage sets the storage mode for the cache.
func WithStorage(storage api.Storage) Option {
	return func(in *DatabaseStore) {
		in.storage = storage
	}
}

// WithFilePath sets the path where the cache file will be stored in the file storage mode.
func WithFilePath(path string) Option {
	return func(in *DatabaseStore) {
		in.filePath = path
	}
}

type DatabaseStore struct {
	mu sync.Mutex

	// storage options for the database.
	storage api.Storage

	// filePath of the data file. Used only when using file storage.
	filePath string

	// poolSize limits the number of concurrent connections to the database.
	poolSize int

	// pool of connections to the database.
	pool *sqlitex.Pool

	// ctx is an internal context for the store.
	ctx context.Context
}

func NewDatabaseStore(ctx context.Context, options ...Option) (Store, error) {
	store := &DatabaseStore{
		ctx:      ctx,
		storage:  defaultStorage,
		poolSize: defaultPoolSize,
	}

	for _, option := range options {
		option(store)
	}

	if err := store.init(); err != nil {
		return nil, fmt.Errorf("failed to initialize database store: %w", err)
	}

	return store, nil
}

func (in *DatabaseStore) init() error {
	var connectionString string
	if in.storage == api.StorageFile {
		if len(in.filePath) == 0 {
			tempDir, err := os.MkdirTemp("", "db-store-*")
			if err != nil {
				return err
			}

			in.filePath = filepath.Join(tempDir, "store.db")
		}
		connectionString = "file:" + in.filePath + "?mode=rwc"
		klog.V(log.LogLevelDefault).InfoS("using file storage", "path", in.filePath)
	} else {
		connectionString = string(in.storage)
		klog.V(log.LogLevelDefault).InfoS("using in-memory storage")
	}

	pool, err := sqlitex.NewPool(connectionString, sqlitex.PoolOptions{PoolSize: in.poolSize})
	if err != nil {
		return err
	}
	in.pool = pool

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	if err := in.migrate(conn); err != nil {
		return err
	}

	return sqlitex.ExecuteScript(conn, createTables, nil)
}

// migrate rebuilds the component table when the schema of an existing database is outdated.
// The store is a cache of the cluster state that is repopulated by the synchronizers, so there is no point in migrating it in place.
func (in *DatabaseStore) migrate(conn *sqlite.Conn) error {
	var version int
	err := sqlitex.ExecuteTransient(conn, `PRAGMA user_version`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			version = stmt.ColumnInt(0)
			return nil
		},
	})
	if err != nil {
		return err
	}
	if version == schemaVersion {
		return nil
	}

	klog.V(log.LogLevelDefault).InfoS("rebuilding component table", "from", version, "to", schemaVersion)
	if err := sqlitex.ExecuteTransient(conn, `DROP TABLE IF EXISTS component`, nil); err != nil {
		return err
	}

	return sqlitex.ExecuteTransient(conn, fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion), nil)
}

func (in *DatabaseStore) take() (*sqlite.Conn, context.CancelFunc, error) {
	timeoutCtx, cancelFunc := context.WithTimeout(in.ctx, defaultQueryTimeout)
	conn, err := in.pool.Take(timeoutCtx)
	if err != nil {
		cancelFunc()
		return nil, nil, err
	}

	return conn, cancelFunc, nil
}

func (in *DatabaseStore) GetResourceHealth(resources []unstructured.Unstructured) (hasPendingResources, hasFailedResources bool, err error) {
	if len(resources) == 0 {
		return false, false, nil
	}

	conn, cancelFunc, err := in.take()
	if err != nil {
		return false, false, fmt.Errorf("failed to get database connection: %w", err)
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	// Build dynamic query with placeholders for each resource
	var sb strings.Builder
	sb.WriteString(`
		SELECT
		CASE 
			WHEN COUNT(*) = 0 THEN 0
			WHEN COUNT(CASE WHEN health IN (1,3) THEN 1 END) > 0 THEN 1
			ELSE 0
		END as has_pending_resources,
		CASE 
			WHEN COUNT(*) = 0 THEN 0
			WHEN COUNT(CASE WHEN health = 2 THEN 1 END) > 0 THEN 1
			ELSE 0
		END as has_failed_resources
		FROM component 
		WHERE applied = 1 AND ("group", version, kind, namespace, name) IN (
	`)

	// Build VALUES clause with placeholders
	valueStrings := make([]string, 0, len(resources))
	args := make([]interface{}, 0, len(resources)*5)

	for _, resource := range resources {
		gvk := resource.GroupVersionKind()
		valueStrings = append(valueStrings, "(?,?,?,?,?)")
		args = append(args,
			gvk.Group,
			gvk.Version,
			gvk.Kind,
			resource.GetNamespace(),
			resource.GetName(),
		)
	}

	sb.WriteString(strings.Join(valueStrings, ","))
	sb.WriteString(")")

	err = sqlitex.ExecuteTransient(conn, sb.String(), &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			hasPendingResources = stmt.ColumnBool(0)
			hasFailedResources = stmt.ColumnBool(1)
			return nil
		},
	})
	if err != nil {
		return false, false, fmt.Errorf("failed to check resource health: %w", err)
	}

	return hasPendingResources, hasFailedResources, nil
}

func (in *DatabaseStore) SaveComponent(obj unstructured.Unstructured) error {
	gvk := obj.GroupVersionKind()
	status, message := common.ToStatusWithMessage(&obj)
	state := NewComponentState(status)
	serviceID := smcommon.GetOwningInventory(obj)

	var nodeName string
	if gvk.Group == "" && gvk.Kind == common.PodKind {
		if nodeName, _, _ = unstructured.NestedString(obj.Object, "spec", "nodeName"); len(nodeName) == 0 {
			return nil // If the pod is not assigned to a node, we don't need to store it
		}

		if serviceID == "" && state == ComponentStateRunning {
			if err := in.DeleteComponent(smcommon.NewStoreKeyFromUnstructured(obj)); err != nil {
				klog.V(log.LogLevelDefault).ErrorS(err, "failed to delete pod", "uid", obj.GetUID())
			}
			klog.V(log.LogLevelDebug).InfoS("skipping pod save", "name", obj.GetName(), "namespace", obj.GetNamespace())
			return nil // If the pod does not belong to any service and is running, we don't need to store it
		}
	}

	var ownerRef *string
	if ownerRefs := obj.GetOwnerReferences(); len(ownerRefs) > 0 {
		ownerRef = lo.ToPtr(string(ownerRefs[0].UID))
		for _, ref := range ownerRefs {
			if ref.Controller != nil && *ref.Controller {
				ownerRef = lo.ToPtr(string(ref.UID))
				break
			}
		}
	}

	serverSHA, err := utils.HashResource(obj)
	if err != nil {
		klog.V(log.LogLevelDefault).ErrorS(err, "failed to calculate resource SHA", "name", obj.GetName(), "namespace", obj.GetNamespace(), "gvk", gvk.String())
		return err
	}

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	in.maybeSaveHookComponent(conn, obj, lo.FromPtr(status), serviceID)

	facts := insights.Extract(&obj, state == ComponentStateRunning, state == ComponentStateFailed, message, time.Now())
	return in.upsertAppliedComponent(conn, obj, lo.FromPtr(ownerRef), nodeName, serviceID, serverSHA, state, facts)
}

func (in *DatabaseStore) upsertAppliedComponent(conn *sqlite.Conn, obj unstructured.Unstructured, ownerRef, nodeName, serviceID, serverSHA string, state ComponentState, facts insights.Facts) error {
	labels, err := encodeComponentLabels(obj)
	if err != nil {
		return err
	}

	gvk := obj.GroupVersionKind()
	return sqlitex.ExecuteTransient(conn, setComponentWithSHA, &sqlitex.ExecOptions{
		Args: []interface{}{
			obj.GetUID(),
			ownerRef,
			gvk.Group,
			gvk.Version,
			gvk.Kind,
			obj.GetNamespace(),
			obj.GetName(),
			state,
			nodeName,
			obj.GetCreationTimestamp().Unix(),
			serviceID,
			smcommon.GetDeletePhase(obj),
			serverSHA,
			true,
			labels,
			facts.Criticality,
			facts.CriticalityReason,
			facts.PriorityClass,
			facts.FailingSince,
			nullablePtr(facts.DesiredReplicas),
			nullablePtr(facts.ReadyReplicas),
			facts.PriorityAnnotation,
			facts.HealthMessage,
			facts.LastSuccessfulTime,
		},
	})
}

func (in *DatabaseStore) SaveComponents(objects []unstructured.Unstructured) error {
	if len(objects) == 0 {
		return nil
	}

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	now := time.Now()
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
		klog.V(log.LogLevelDebug).InfoS("saved components in batch",
			"count", len(objects),
			"duration", time.Since(now),
		)
	}()

	var sb strings.Builder
	sb.WriteString(`
		INSERT INTO component (
		  uid,
		  parent_uid,
		  "group",
		  version,
		  kind,
		  namespace,
		  name,
		  health,
		  node,
		  created_at,
		  service_id,
		  delete_phase,
		  server_sha,
		  applied,
		  labels,
		  criticality,
		  criticality_reason,
		  priority_class,
		  failing_since,
		  desired_replicas,
		  ready_replicas,
		  priority_annotation,
		  health_message,
		  last_success
		) VALUES `)

	valueStrings := make([]string, 0, len(objects))

	for _, obj := range objects {
		var nodeName string
		gvk := obj.GroupVersionKind()
		serviceID := smcommon.GetOwningInventory(obj)
		status, message := common.ToStatusWithMessage(&obj)
		state := NewComponentState(status)

		if gvk.Group == "" && gvk.Kind == common.PodKind {
			if nodeName, _, _ = unstructured.NestedString(obj.Object, "spec", "nodeName"); len(nodeName) == 0 {
				continue // If the pod is not assigned to a node, we don't need to store it
			}

			if serviceID == "" && state == ComponentStateRunning {
				if err := in.deleteComponent(conn, smcommon.NewStoreKeyFromUnstructured(obj)); err != nil {
					klog.V(log.LogLevelDefault).ErrorS(err, "failed to delete pod", "uid", obj.GetUID())
				}
				klog.V(log.LogLevelDebug).InfoS("skipping pod save", "name", obj.GetName(), "namespace", obj.GetNamespace())
				continue // If the pod does not belong to any service and is running, we don't need to store it
			}
		}

		var ownerRef *string
		if ownerRefs := obj.GetOwnerReferences(); len(ownerRefs) > 0 {
			ownerRef = lo.ToPtr(string(ownerRefs[0].UID))
			for _, ref := range ownerRefs {
				if ref.Controller != nil && *ref.Controller {
					ownerRef = lo.ToPtr(string(ref.UID))
					break
				}
			}
		}

		serverSHA, err := utils.HashResource(obj)
		if err != nil {
			klog.V(log.LogLevelDefault).ErrorS(err, "failed to calculate resource SHA", "name", obj.GetName(), "namespace", obj.GetNamespace(), "gvk", gvk.String())
			continue
		}

		labels, err := encodeComponentLabels(obj)
		if err != nil {
			klog.V(log.LogLevelDefault).ErrorS(err, "failed to encode resource labels", "name", obj.GetName(), "namespace", obj.GetNamespace(), "gvk", gvk.String())
			continue
		}

		facts := insights.Extract(&obj, state == ComponentStateRunning, state == ComponentStateFailed, message, now)

		valueStrings = append(valueStrings, fmt.Sprintf("('%s','%s','%s','%s','%s','%s','%s',%d,'%s',%d,'%s','%s','%s', 1, '%s', %d,'%s','%s',%d,%s,%s,'%s','%s',%d)",
			obj.GetUID(),
			lo.FromPtr(ownerRef),
			gvk.Group,
			gvk.Version,
			gvk.Kind,
			obj.GetNamespace(),
			obj.GetName(),
			int(state),
			nodeName,
			obj.GetCreationTimestamp().Unix(),
			serviceID,
			smcommon.GetDeletePhase(obj),
			serverSHA,
			escapeSQLString(labels),
			facts.Criticality,
			escapeSQLString(facts.CriticalityReason),
			escapeSQLString(facts.PriorityClass),
			facts.FailingSince,
			sqlPtr(facts.DesiredReplicas),
			sqlPtr(facts.ReadyReplicas),
			escapeSQLString(facts.PriorityAnnotation),
			escapeSQLString(facts.HealthMessage),
			facts.LastSuccessfulTime,
		))
	}

	if len(valueStrings) == 0 {
		return nil // Nothing to insert
	}

	sb.WriteString(strings.Join(valueStrings, ","))
	sb.WriteString(` ON CONFLICT("group", version, kind, namespace, name) DO UPDATE SET
	  uid = excluded.uid,
	  ` + ownershipUpsert + `
	  health = excluded.health,
	  node = excluded.node,
	  created_at = excluded.created_at,
      delete_phase = excluded.delete_phase,
	  server_sha = excluded.server_sha,
	  applied = excluded.applied,
	  labels = excluded.labels,
	  ` + factsUpsert + `
	`)

	in.maybeSaveHookComponents(conn, objects)

	return sqlitex.Execute(conn, sb.String(), nil)
}

func (in *DatabaseStore) SaveUnsyncedComponents(objects []unstructured.Unstructured) error {
	if len(objects) == 0 {
		return nil
	}

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	now := time.Now()
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
		klog.V(log.LogLevelDebug).InfoS("saved unsynced components in batch",
			"count", len(objects),
			"duration", time.Since(now),
		)
	}()

	var sb strings.Builder
	sb.WriteString(`
		INSERT INTO component (
		  uid,
		  parent_uid,
		  "group",
		  version,
		  kind,
		  namespace,
		  name,
		  node,
		  service_id,
		  delete_phase
		) VALUES `)

	valueStrings := make([]string, 0, len(objects))

	for _, obj := range objects {
		var nodeName string
		gvk := obj.GroupVersionKind()
		serviceID := smcommon.GetOwningInventory(obj)

		if gvk.Group == "" && gvk.Kind == common.PodKind {
			if nodeName, _, _ = unstructured.NestedString(obj.Object, "spec", "nodeName"); len(nodeName) == 0 {
				continue // If the pod is not assigned to a node, we don't need to store it
			}
		}

		var ownerRef *string
		if ownerRefs := obj.GetOwnerReferences(); len(ownerRefs) > 0 {
			ownerRef = lo.ToPtr(string(ownerRefs[0].UID))
			for _, ref := range ownerRefs {
				if ref.Controller != nil && *ref.Controller {
					ownerRef = lo.ToPtr(string(ref.UID))
					break
				}
			}
		}

		valueStrings = append(valueStrings, fmt.Sprintf("('%s','%s','%s','%s','%s','%s','%s', '%s', '%s','%s')",
			obj.GetUID(),
			lo.FromPtr(ownerRef),
			gvk.Group,
			gvk.Version,
			gvk.Kind,
			obj.GetNamespace(),
			obj.GetName(),
			nodeName,
			serviceID,
			smcommon.GetDeletePhase(obj),
		))
	}

	if len(valueStrings) == 0 {
		return nil // Nothing to insert
	}

	sb.WriteString(strings.Join(valueStrings, ","))
	sb.WriteString(` ON CONFLICT("group", version, kind, namespace, name) DO UPDATE SET
	  uid = excluded.uid,
	  parent_uid = excluded.parent_uid,
	  node = excluded.node,
	  service_id = excluded.service_id,
	  delete_phase = excluded.delete_phase
	WHERE component.applied = 0
	   OR component.service_id IS NULL
	   OR component.service_id = ''
	   OR component.service_id = excluded.service_id
	`)

	return sqlitex.Execute(conn, sb.String(), nil)
}

func (in *DatabaseStore) SaveComponentAttributes(obj client.ComponentChildAttributes, args ...any) error {
	conn, err := in.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer in.pool.Put(conn)

	if len(args) != 3 {
		args = []any{nil, nil, nil}
	}

	state := NewComponentState(obj.State)
	var criticality insights.Criticality
	if state != ComponentStateRunning || insights.IsRootKind(obj.Kind) {
		criticality = insights.Classify(obj.Kind, lo.FromPtr(obj.Namespace), obj.Name, "")
	}
	var failingSince int64
	if state == ComponentStateFailed {
		failingSince = time.Now().Unix()
	}

	return sqlitex.ExecuteTransient(conn, setComponent, &sqlitex.ExecOptions{
		Args: append(append([]interface{}{
			obj.UID,
			lo.FromPtr(obj.ParentUID),
			lo.FromPtr(obj.Group),
			obj.Version,
			obj.Kind,
			lo.FromPtr(obj.Namespace),
			obj.Name,
			state,
			true,
		}, args...), criticality.Score, criticality.Reason, failingSince),
	})
}

func (in *DatabaseStore) SyncServiceComponents(serviceID string, resources []unstructured.Unstructured) error {
	// Get the list of all components for the service from the store.
	components, err := in.GetServiceComponents(serviceID, false)
	if err != nil {
		return err
	}

	// Create a set of keys for an easy lookup.
	componentKeys := containers.NewSet[smcommon.Key]()
	for _, component := range components {
		componentKeys.Add(component.Key())
	}

	// Create a set of keys for an easy lookup and an array of resources that are not in the store yet.
	// Skip resources that do not have an apply phase, i.e., resources with skip or invalid phase.
	resourceKeys := containers.NewSet[smcommon.Key]()
	resourcesToSave := make([]unstructured.Unstructured, 0, len(resources))
	for _, resource := range resources {
		resourceKey := smcommon.NewKeyFromUnstructured(resource)
		resourceKeys.Add(resourceKey)

		if !componentKeys.Has(resourceKey) && smcommon.HasApplyPhase(resource) {
			resourcesToSave = append(resourcesToSave, resource)
		}
	}

	// Check if all components that were not applied yet are still present in the resources.
	// Those that are not present anymore should be deleted from the store.
	componentsToDelete := containers.NewSet[smcommon.StoreKey]()
	for _, component := range components {
		if !resourceKeys.Has(component.Key()) {
			componentsToDelete.Add(component.StoreKey())
		}
	}

	if err = in.DeleteUnsyncedComponentsByKeys(componentsToDelete); err != nil {
		return err
	}

	// Save resources to the store.
	return in.SaveUnsyncedComponents(resourcesToSave)
}

func (in *DatabaseStore) DeleteUnsyncedComponentsByKeys(objects containers.Set[smcommon.StoreKey]) error {
	if len(objects) == 0 {
		return nil
	}

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	var sb strings.Builder
	sb.WriteString(`DELETE FROM component WHERE ("group", version, kind, namespace, name) IN (`)

	valueStrings := make([]string, 0, len(objects))
	args := make([]interface{}, 0, len(objects)*5)

	for obj := range objects {
		valueStrings = append(valueStrings, "(?,?,?,?,?)")
		args = append(args, obj.GVK.Group, obj.GVK.Version, obj.GVK.Kind, obj.Namespace, obj.Name)
	}

	sb.WriteString(strings.Join(valueStrings, ","))
	sb.WriteString(") AND applied = 0")

	return sqlitex.ExecuteTransient(conn, sb.String(), &sqlitex.ExecOptions{Args: args})
}

func (in *DatabaseStore) GetComponentAttributes(serviceID string, isDeleting bool) ([]client.ComponentAttributes, error) {
	// If service is being deleted we can ignore children and only applied components should be returned.
	// Logic to remove already deleted hook resources from the result is not needed in that case.
	// Service is considered as deleted when all its resources have been removed.
	if isDeleting {
		components, err := in.GetServiceComponents(serviceID, true)
		if err != nil {
			return nil, err
		}

		return components.ComponentAttributes(), nil
	}

	// Fetch components with their children.
	components, err := in.GetServiceComponentsWithChildren(serviceID, false)
	if err != nil {
		return nil, fmt.Errorf("failed to get service components: %w", err)
	}

	// Exclude non-existing hook components with a deletion policy that have reached their desired state.
	hooks, err := in.GetHookComponents(serviceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get hook components: %w", err)
	}

	keyToHookComponent := make(map[smcommon.Key]smcommon.HookComponent)
	for _, hook := range hooks {
		keyToHookComponent[hook.StoreKey().Key()] = hook
	}

	attributes := make([]client.ComponentAttributes, 0, len(components))
	for _, component := range components {
		componentKey := smcommon.NewStoreKeyFromComponentAttributes(component).Key()
		if hook, ok := keyToHookComponent[componentKey]; ok && hook.HadDesiredState() {
			continue
		}

		attributes = append(attributes, component)
	}

	return attributes, nil
}

func (in *DatabaseStore) SetServiceChildren(serviceID, parentUID string, keys []smcommon.StoreKey) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}

	conn, cancelFunc, err := in.take()
	if err != nil {
		return 0, err
	}
	now := time.Now()
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
		klog.V(log.LogLevelDebug).InfoS("saved components in batch",
			"count", len(keys),
			"duration", time.Since(now),
		)
	}()

	updatedCount := 0

	err = WithTransaction(conn, func() error {
		stmt := `
		UPDATE component
		SET parent_uid = ?, service_id = ?
		WHERE "group" = ? AND version = ? AND kind = ? AND namespace = ? AND name = ?
		RETURNING 1
`
		for _, key := range keys {
			gvk := key.GVK
			err = sqlitex.Execute(conn, stmt, &sqlitex.ExecOptions{
				Args: []interface{}{
					parentUID,
					serviceID,
					gvk.Group,
					gvk.Version,
					gvk.Kind,
					key.Namespace,
					key.Name,
				},
				ResultFunc: func(_ *sqlite.Stmt) error {
					updatedCount++
					return nil
				},
			})
			if err != nil {
				return err
			}
		}

		return nil
	})

	return updatedCount, err
}

func (in *DatabaseStore) GetAppliedComponent(obj unstructured.Unstructured) (result *smcommon.Component, err error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return result, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	gvk := obj.GroupVersionKind()

	err = sqlitex.ExecuteTransient(conn, getAppliedComponent, &sqlitex.ExecOptions{
		Args: []interface{}{obj.GetName(), obj.GetNamespace(), gvk.Group, gvk.Version, gvk.Kind},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			labels, err := decodeComponentLabels(stmt.ColumnText(14))
			if err != nil {
				return err
			}
			result = &smcommon.Component{
				UID:                  stmt.ColumnText(0),
				Group:                stmt.ColumnText(1),
				Version:              stmt.ColumnText(2),
				Kind:                 stmt.ColumnText(3),
				Namespace:            stmt.ColumnText(4),
				Name:                 stmt.ColumnText(5),
				Status:               ComponentState(stmt.ColumnInt32(6)).String(),
				ParentUID:            stmt.ColumnText(7),
				ManifestSHA:          stmt.ColumnText(8),
				TransientManifestSHA: stmt.ColumnText(9),
				ApplySHA:             stmt.ColumnText(10),
				ServerSHA:            stmt.ColumnText(11),
				ServiceID:            stmt.ColumnText(12),
				Manifest:             stmt.ColumnBool(13),
				Labels:               labels,
			}
			return nil
		},
	})

	return result, err
}

func (in *DatabaseStore) GetAppliedComponentByUID(uid types.UID) (result *client.ComponentChildAttributes, err error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return result, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	err = sqlitex.ExecuteTransient(conn, getAppliedComponentByUID, &sqlitex.ExecOptions{
		Args: []interface{}{uid},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			result = &client.ComponentChildAttributes{
				UID:       stmt.ColumnText(0),
				Group:     lo.EmptyableToPtr(stmt.ColumnText(1)),
				Version:   stmt.ColumnText(2),
				Kind:      stmt.ColumnText(3),
				Namespace: lo.EmptyableToPtr(stmt.ColumnText(4)),
				Name:      stmt.ColumnText(5),
				State:     ComponentState(stmt.ColumnInt32(6)).Attribute(),
				ParentUID: lo.EmptyableToPtr(stmt.ColumnText(7)),
			}
			return nil
		},
	})

	return result, err
}

func (in *DatabaseStore) GetPriorityAnnotation(uid types.UID) (annotation string, found bool, err error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return "", false, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	err = sqlitex.ExecuteTransient(conn, getPriorityAnnotation, &sqlitex.ExecOptions{
		Args: []interface{}{uid},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			annotation, found = stmt.ColumnText(0), true
			return nil
		},
	})

	return annotation, found, err
}

func (in *DatabaseStore) GetAppliedComponentsByGVK(gvk schema.GroupVersionKind) (result []smcommon.Component, err error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return result, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	err = sqlitex.ExecuteTransient(conn, getAppliedComponentsByGVK, &sqlitex.ExecOptions{
		Args: []interface{}{gvk.Group, gvk.Version, gvk.Kind},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			result = append(result, smcommon.Component{
				UID:         stmt.ColumnText(0),
				Group:       stmt.ColumnText(1),
				Version:     stmt.ColumnText(2),
				Kind:        stmt.ColumnText(3),
				Namespace:   stmt.ColumnText(4),
				Name:        stmt.ColumnText(5),
				ServerSHA:   stmt.ColumnText(6),
				DeletePhase: stmt.ColumnText(7),
				Manifest:    stmt.ColumnBool(8),
			})

			return nil
		},
	})

	return result, err
}

func (in *DatabaseStore) DeleteComponent(key smcommon.StoreKey) error {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return in.deleteComponent(conn, key)
}

func (in *DatabaseStore) deleteComponent(conn *sqlite.Conn, key smcommon.StoreKey) error {
	return sqlitex.ExecuteTransient(conn, `DELETE FROM component WHERE "group" = ? AND version = ? AND kind = ? AND namespace = ? AND name = ?`,
		&sqlitex.ExecOptions{Args: []any{key.GVK.Group, key.GVK.Version, key.GVK.Kind, key.Namespace, key.Name}})
}

func (in *DatabaseStore) DeleteComponents(group, version, kind string) error {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return sqlitex.ExecuteTransient(
		conn, `DELETE FROM component WHERE "group" = ? AND version = ? AND kind = ?`,
		&sqlitex.ExecOptions{Args: []any{group, version, kind}})
}

func (in *DatabaseStore) GetServiceComponents(serviceID string, onlyApplied bool) (smcommon.Components, error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return nil, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	var sb strings.Builder
	sb.WriteString(`SELECT uid, parent_uid, "group", version, kind, name, namespace, health, delete_phase, manifest, applied, labels
	FROM component WHERE service_id = ?`)
	if onlyApplied {
		sb.WriteString(" AND applied = 1")
	}

	// Return only if created from an original manifest set
	// of a service or if it doesn't have any parent.
	// Introduced to filter out components that have copied annotations
	// from parents but are not part of the original manifest set.
	sb.WriteString(` AND (manifest = 1 OR (parent_uid IS NULL OR parent_uid = ''))`)

	result := make([]smcommon.Component, 0)
	err = sqlitex.ExecuteTransient(conn, sb.String(), &sqlitex.ExecOptions{
		Args: []interface{}{serviceID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			labels, err := decodeComponentLabels(stmt.ColumnText(11))
			if err != nil {
				return err
			}
			result = append(result, smcommon.Component{
				UID:         stmt.ColumnText(0),
				ParentUID:   stmt.ColumnText(1),
				Group:       stmt.ColumnText(2),
				Version:     stmt.ColumnText(3),
				Kind:        stmt.ColumnText(4),
				Name:        stmt.ColumnText(5),
				Namespace:   stmt.ColumnText(6),
				Status:      lo.Ternary(stmt.ColumnBool(10), ComponentState(stmt.ColumnInt32(7)), ComponentStatePending).String(), // Always mark as pending if resource was not applied.
				ServiceID:   serviceID,
				DeletePhase: stmt.ColumnText(8),
				Manifest:    stmt.ColumnBool(9),
				Labels:      labels,
			})
			return nil
		},
	})

	return result, err
}

func (in *DatabaseStore) GetServiceComponentsWithChildren(serviceID string, onlyApplied bool) ([]client.ComponentAttributes, error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return nil, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	var sb strings.Builder
	// service_components CTE selects top-level components belonging to the service.
	// Only returns components that are part of the original manifest or have no parent.
	sb.WriteString(`
		WITH service_components AS (
			SELECT uid, "group", version, kind, name, namespace, health, applied
			FROM component 
			WHERE service_id = ?`)
	if onlyApplied {
		sb.WriteString(" AND applied = 1")
	}
	sb.WriteString(` AND (manifest = 1 OR (parent_uid IS NULL OR parent_uid = ''))
		),`)

	// component_children CTE recursively finds all descendants of service components.
	// root_component_uid tracks which service component each child belongs to.
	// level tracks recursion depth and stops at 4.
	sb.WriteString(`
		component_children AS (
			SELECT 
				sc.uid as root_component_uid,
				child.uid,
				child."group",
				child.version,
				child.kind,
				child.namespace,
				child.name,
				child.health,
                child.applied,
				child.parent_uid,
				1 as level
			FROM service_components sc
			JOIN component child ON child.parent_uid = sc.uid AND child.parent_uid != ''
			
			UNION ALL
			
			SELECT 
				cc.root_component_uid,
				c.uid,
				c."group",
				c.version,
				c.kind,
				c.namespace,
				c.name,
				c.health,
				c.applied,
				c.parent_uid,
				cc.level + 1
			FROM component_children cc
			JOIN component c ON c.parent_uid = cc.uid AND c.parent_uid != ''
			WHERE cc.level < 4
		)`)

	// Final SELECT combines components and children into one result set.
	// row_type distinguishes between service components and their children.
	// root_component_uid is used to attach children to the correct parent component.
	sb.WriteString(`
		SELECT 
			'component' as row_type,
			sc.uid,
			sc."group",
			sc.version,
			sc.kind,
			sc.name,
			sc.namespace,
			sc.health,
			sc.applied,
			'' as parent_uid,
			'' as root_component_uid
		FROM service_components sc
		UNION ALL
		SELECT 
			'child' as row_type,
			cc.uid,
			cc."group",
			cc.version,
			cc.kind,
			cc.name,
			cc.namespace,
			cc.health,
			cc.applied,
			cc.parent_uid,
			cc.root_component_uid
		FROM component_children cc
		WHERE cc.root_component_uid != ''
	`)

	componentMap := make(map[string]*client.ComponentAttributes)      // Map to store component attributes by store key
	childrenMap := make(map[string][]client.ComponentChildAttributes) // Map to store children by root component UID
	err = sqlitex.ExecuteTransient(conn, sb.String(), &sqlitex.ExecOptions{
		Args: []interface{}{serviceID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rowType := stmt.ColumnText(0)
			uid := stmt.ColumnText(1)
			group := stmt.ColumnText(2)
			version := stmt.ColumnText(3)
			kind := stmt.ColumnText(4)
			name := stmt.ColumnText(5)
			namespace := stmt.ColumnText(6)
			health := lo.Ternary(stmt.ColumnBool(8), ComponentState(stmt.ColumnInt32(7)), ComponentStatePending).Attribute() // Always mark as pending if resource was not applied.
			key := smcommon.NewKey(group, version, kind, namespace, name)

			if rowType == "component" {
				componentMap[key.String()] = &client.ComponentAttributes{
					UID:       lo.ToPtr(uid),
					Synced:    true,
					Group:     group,
					Version:   version,
					Kind:      kind,
					Name:      name,
					Namespace: namespace,
					State:     health,
				}
			} else {
				// Child row
				rootComponentUID := stmt.ColumnText(10)
				parentUID := stmt.ColumnText(9)
				child := client.ComponentChildAttributes{
					UID:       uid,
					Group:     lo.EmptyableToPtr(group),
					Version:   version,
					Kind:      kind,
					Namespace: lo.EmptyableToPtr(namespace),
					Name:      name,
					State:     health,
					ParentUID: lo.EmptyableToPtr(parentUID),
				}
				childrenMap[rootComponentUID] = append(childrenMap[rootComponentUID], child)
			}
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get service components with children: %w", err)
	}

	// Build result with children attached
	result := make([]client.ComponentAttributes, 0, len(componentMap))
	for _, attr := range componentMap {
		attr.Children = make([]*client.ComponentChildAttributes, 0)
		if attr.UID != nil && *attr.UID != "" {
			if children, ok := childrenMap[*attr.UID]; ok {
				attr.Children = lo.ToSlicePtr(children)
			}
		}
		result = append(result, *attr)
	}

	return result, nil
}

// GetFailingRoots returns the roots of all failures in the cluster, see failingRoots.
func (in *DatabaseStore) GetFailingRoots() (result []insights.Root, err error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return nil, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	// both statements must see the same state of the store
	err = withReadTransaction(conn, func() error {
		err := sqlitex.ExecuteTransient(conn, failingRoots, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				root, err := scanRoot(stmt)
				if err != nil {
					return err
				}
				result = append(result, root)
				return nil
			},
		})
		if err != nil || len(result) == 0 {
			return err
		}

		byUID := make(map[string]*insights.Root, len(result))
		for i := range result {
			byUID[result[i].UID] = &result[i]
		}

		return sqlitex.ExecuteTransient(conn, failingRootsDescendants, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				root, ok := byUID[stmt.ColumnText(0)]
				if !ok {
					return nil
				}
				if root.Descendants == nil {
					root.Descendants = make(map[string]insights.Descendants)
				}
				root.Descendants[stmt.ColumnText(1)] = insights.Descendants{
					Failed:  int(stmt.ColumnInt64(2)),
					Pending: int(stmt.ColumnInt64(3)),
				}
				return nil
			},
		})
	})

	return result, err
}

// rootState is failed when the root itself is failing, and pending otherwise, as a root is either failing or owns
// something that is. The stored state of a healthy owner of a failing object must not leak to scripts.
func rootState(state ComponentState) string {
	if state == ComponentStateFailed {
		return "failed"
	}

	return "pending"
}

func scanRoot(stmt *sqlite.Stmt) (insights.Root, error) {
	labels, err := decodeComponentLabels(stmt.ColumnText(16))
	if err != nil {
		return insights.Root{}, fmt.Errorf("failed to decode labels of %s: %w", stmt.ColumnText(5), err)
	}

	root := insights.Root{
		UID:                stmt.ColumnText(0),
		Group:              stmt.ColumnText(1),
		Version:            stmt.ColumnText(2),
		Kind:               stmt.ColumnText(3),
		Namespace:          stmt.ColumnText(4),
		Name:               stmt.ColumnText(5),
		ServiceID:          stmt.ColumnText(6),
		PriorityClass:      stmt.ColumnText(7),
		HealthMessage:      stmt.ColumnText(8),
		CreatedAt:          unixTime(stmt.ColumnInt64(11)),
		FailingSince:       unixTime(stmt.ColumnInt64(12)),
		Criticality:        int(stmt.ColumnInt64(13)),
		CriticalityReason:  stmt.ColumnText(14),
		PriorityAnnotation: stmt.ColumnText(15),
		Labels:             labels,
		State:              rootState(ComponentState(stmt.ColumnInt32(17))),
	}
	if root.Criticality == 0 {
		// Only failing objects and root kinds are classified when they are written. The top-most owner of a failure can be
		// a healthy object of any other kind, like a ReplicaSet owned by a Rollout.
		c := insights.Classify(root.Kind, root.Namespace, root.Name, root.PriorityClass)
		root.Criticality, root.CriticalityReason = c.Score, c.Reason
	}
	if stmt.ColumnType(9) != sqlite.TypeNull {
		root.DesiredReplicas = new(stmt.ColumnInt64(9))
	}
	if stmt.ColumnType(10) != sqlite.TypeNull {
		root.ReadyReplicas = new(stmt.ColumnInt64(10))
	}
	return root, nil
}

func unixTime(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

// GetComponentInsights returns the failing roots with their built-in priorities.
func (in *DatabaseStore) GetComponentInsights() ([]client.ClusterInsightComponentAttributes, error) {
	roots, err := in.GetFailingRoots()
	if err != nil {
		return nil, err
	}

	return insights.Attributes(insights.Summarize(roots, nil, time.Now()).Entries), nil
}

func (in *DatabaseStore) GetComponentCounts() (nodeCount, namespaceCount int64, err error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	err = sqlitex.ExecuteTransient(conn, serverCounts, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			nodeCount = stmt.ColumnInt64(0)
			namespaceCount = stmt.ColumnInt64(1)
			return nil
		},
	})
	return
}

func (in *DatabaseStore) GetNodeStatistics() ([]*client.NodeStatisticAttributes, error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return nil, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	result := make([]*client.NodeStatisticAttributes, 0)
	err = sqlitex.ExecuteTransient(conn, nodeStatistics, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			pendingPods := stmt.ColumnInt64(1)
			result = append(result, &client.NodeStatisticAttributes{
				Name:        lo.ToPtr(stmt.ColumnText(0)),
				PendingPods: &pendingPods,
				Health:      NodeStatisticHealth(pendingPods),
			})
			return nil
		},
	})
	return result, err
}

// GetHealthScore returns the health score computed from the failing roots with their built-in priorities.
func (in *DatabaseStore) GetHealthScore() (int64, error) {
	roots, err := in.GetFailingRoots()
	if err != nil {
		return 0, err
	}

	return insights.Summarize(roots, nil, time.Now()).HealthScore, nil
}

func (in *DatabaseStore) UpdateComponentSHA(obj unstructured.Unstructured, shaType SHAType) error {
	gvk := obj.GroupVersionKind()

	sha, err := utils.HashResource(obj)
	if err != nil {
		return err
	}

	var column string
	switch shaType {
	case ManifestSHA:
		column = "manifest_sha"
	case TransientManifestSHA:
		column = "transient_manifest_sha"
	case ApplySHA:
		column = "apply_sha"
	case ServerSHA:
		column = "server_sha"
	default:
		return fmt.Errorf("unsupported SHAType: %v", shaType)
	}

	query := fmt.Sprintf(`
		UPDATE component
		SET %s = ?
		WHERE "group" = ? AND version = ? AND kind = ? AND namespace = ? AND name = ?`,
		column,
	)

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: []interface{}{
			sha,       // SET value
			gvk.Group, // WHERE clause
			gvk.Version,
			gvk.Kind,
			obj.GetNamespace(),
			obj.GetName(),
		},
	})
}

func (in *DatabaseStore) CommitTransientSHA(obj unstructured.Unstructured) error {
	gvk := obj.GroupVersionKind()

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return sqlitex.ExecuteTransient(conn, commitTransientSHA, &sqlitex.ExecOptions{
		Args: []interface{}{
			gvk.Group, gvk.Version, gvk.Kind, obj.GetNamespace(), obj.GetName(), // WHERE clause parameters
		},
	})
}

func (in *DatabaseStore) SyncAppliedResource(obj unstructured.Unstructured) error {
	gvk := obj.GroupVersionKind()
	serviceID := smcommon.GetOwningInventory(obj)

	sha, err := utils.HashResource(obj)
	if err != nil {
		return err
	}

	labels, err := encodeComponentLabels(obj)
	if err != nil {
		return err
	}

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return sqlitex.ExecuteTransient(conn, `
		UPDATE component 
		SET 
		    apply_sha = ?,
		    server_sha = ?,
			manifest_sha = CASE 
				WHEN transient_manifest_sha IS NULL OR transient_manifest_sha = '' 
				THEN manifest_sha 
				ELSE transient_manifest_sha 
			END,
			transient_manifest_sha = NULL,
			manifest = 1,
			applied = 1,
			service_id = CASE WHEN ? = '' THEN service_id ELSE ? END,
			labels = ?
		WHERE "group" = ? 
		  AND version = ? 
		  AND kind = ? 
		  AND namespace = ? 
		  AND name = ?
	`, &sqlitex.ExecOptions{
		Args: []interface{}{
			sha,       // Apply SHA.
			sha,       // Server SHA.
			serviceID, // Owning service, empty keeps the current one.
			serviceID,
			labels,
			gvk.Group, gvk.Version, gvk.Kind, obj.GetNamespace(), obj.GetName(), // WHERE clause parameters.
		},
	})
}

func (in *DatabaseStore) ExpireSHA(obj unstructured.Unstructured) error {
	gvk := obj.GroupVersionKind()

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return sqlitex.ExecuteTransient(conn, expireSHA, &sqlitex.ExecOptions{
		Args: []interface{}{
			gvk.Group, gvk.Version, gvk.Kind, obj.GetNamespace(), obj.GetName(), // WHERE clause parameters
		},
	})
}

func (in *DatabaseStore) SetComponentUnsynced(obj unstructured.Unstructured) error {
	gvk := obj.GroupVersionKind()

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}

	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return sqlitex.ExecuteTransient(conn, setComponentUnsynced, &sqlitex.ExecOptions{
		Args: []interface{}{gvk.Group, gvk.Version, gvk.Kind, obj.GetNamespace(), obj.GetName()},
	})
}

func (in *DatabaseStore) Expire(serviceID string) error {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return sqlitex.ExecuteTransient(conn, expire, &sqlitex.ExecOptions{
		Args: []interface{}{serviceID},
	})
}

func (in *DatabaseStore) ExpireOlderThan(ttl time.Duration) error {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	cutoff := time.Now().Add(-ttl).Unix()

	return sqlitex.ExecuteTransient(conn, expireOlderThan, &sqlitex.ExecOptions{
		Args: []interface{}{cutoff},
	})
}

func (in *DatabaseStore) maybeSaveHookComponent(conn *sqlite.Conn, resource unstructured.Unstructured, state client.ComponentState, serviceID string) {
	if serviceID == "" {
		klog.V(log.LogLevelTrace).InfoS("service ID is empty, skipping saving hook")
		return
	}

	// Health check recognizes resources being deleted as pending.
	// Skipping to avoid recording pending as the last state,
	// which would prevent proper check if a hook has reached its desired state.
	if resource.GetDeletionTimestamp() != nil {
		klog.V(log.LogLevelTrace).InfoS("resource is being deleted, skipping saving hook",
			"resource", resource, "state", state)
		return
	}

	if !smcommon.HasSyncPhaseHookDeletePolicy(resource) {
		klog.V(log.LogLevelTrace).InfoS("resource does not have delete policy, skipping saving hook",
			"resource", resource, "state", state)
		return
	}

	gvk := resource.GroupVersionKind()

	if err := sqlitex.Execute(conn, setHookComponent, &sqlitex.ExecOptions{
		Args: []any{
			gvk.Group,
			gvk.Version,
			gvk.Kind,
			resource.GetNamespace(),
			resource.GetName(),
			resource.GetUID(),
			NewComponentState(&state),
			serviceID,
			smcommon.GetPhaseHookDeletePolicy(resource),
		}}); err != nil {
		klog.V(log.LogLevelMinimal).ErrorS(err, "failed to save hook", "resource", resource)
	}
}

func (in *DatabaseStore) maybeSaveHookComponents(conn *sqlite.Conn, resources []unstructured.Unstructured) {
	count := len(resources)
	if count == 0 {
		return // Nothing to insert
	}

	var sb strings.Builder
	sb.WriteString(`INSERT INTO hook_component ("group", version, kind, namespace, name, uid, status, service_id, delete_policies) VALUES `)

	valueStrings := make([]string, 0, len(resources))
	for _, resource := range resources {
		serviceID := smcommon.GetOwningInventory(resource)
		state := lo.FromPtr(common.ToStatus(&resource))

		if serviceID == "" {
			klog.V(log.LogLevelTrace).InfoS("service ID is empty, skipping saving hook")
			continue
		}

		// The health check logic marks resources being deleted as pending.
		// This would cause issues when checking if a hook has reached its desired state, so we skip in that case.
		if resource.GetDeletionTimestamp() != nil {
			klog.V(log.LogLevelTrace).InfoS("resource is being deleted, skipping saving hook",
				"resource", resource, "state", state)
			continue
		}

		if !smcommon.HasSyncPhaseHookDeletePolicy(resource) {
			klog.V(log.LogLevelTrace).InfoS("resource does not have delete policy, skipping saving hook",
				"resource", resource, "state", state)
			continue
		}

		gvk := resource.GroupVersionKind()
		valueStrings = append(valueStrings,
			fmt.Sprintf("('%s','%s','%s','%s','%s','%s','%d','%s','%s')", gvk.Group, gvk.Version, gvk.Kind,
				resource.GetNamespace(), resource.GetName(), resource.GetUID(), NewComponentState(&state), serviceID,
				smcommon.GetPhaseHookDeletePolicy(resource)))
	}

	if len(valueStrings) == 0 {
		return // Nothing to insert
	}

	sb.WriteString(strings.Join(valueStrings, ","))
	sb.WriteString(` ON CONFLICT("group", version, kind, namespace, name) DO UPDATE SET
		uid = excluded.uid,
		status = excluded.status,
		service_id = excluded.service_id`)

	if err := sqlitex.Execute(conn, sb.String(), nil); err != nil {
		klog.V(log.LogLevelMinimal).ErrorS(err, "failed to save hook", "resources", resources)
	}
}

func (in *DatabaseStore) GetHookComponents(serviceID string) ([]smcommon.HookComponent, error) {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return nil, err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	result := make([]smcommon.HookComponent, 0)
	err = sqlitex.ExecuteTransient(
		conn,
		`SELECT "group", version, kind, namespace, name, uid, status, manifest_sha, delete_policies FROM hook_component WHERE service_id = ?`,
		&sqlitex.ExecOptions{
			Args: []interface{}{serviceID},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				result = append(result, smcommon.HookComponent{
					Group:          stmt.ColumnText(0),
					Version:        stmt.ColumnText(1),
					Kind:           stmt.ColumnText(2),
					Namespace:      stmt.ColumnText(3),
					Name:           stmt.ColumnText(4),
					UID:            stmt.ColumnText(5),
					Status:         ComponentState(stmt.ColumnInt32(6)).String(),
					ManifestSHA:    stmt.ColumnText(7),
					ServiceID:      serviceID,
					DeletePolicies: smcommon.SplitHookDeletePolicy(stmt.ColumnText(8)),
				})
				return nil
			},
		})

	return result, err
}

func (in *DatabaseStore) SaveHookComponentWithManifestSHA(manifest, appliedResource unstructured.Unstructured) error {
	serviceID := smcommon.GetOwningInventory(manifest)
	if serviceID == "" {
		klog.V(log.LogLevelTrace).InfoS("service ID is empty, skipping saving hook")
		return nil
	}

	if !smcommon.HasSyncPhaseHookDeletePolicy(manifest) {
		klog.V(log.LogLevelTrace).InfoS("resource does not have delete policy, skipping saving hook")
		return nil
	}

	manifestSHA, err := utils.HashResource(manifest)
	if err != nil {
		return err
	}
	if manifestSHA == "" {
		klog.V(log.LogLevelTrace).InfoS("manifest SHA empty, skipping saving hook")
		return nil
	}

	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	gvk := manifest.GroupVersionKind()

	return sqlitex.Execute(
		conn,
		setHookComponentWithManifestSHA,
		&sqlitex.ExecOptions{
			Args: []any{
				gvk.Group,
				gvk.Version,
				gvk.Kind,
				manifest.GetNamespace(),
				manifest.GetName(),
				appliedResource.GetUID(),
				NewComponentState(common.ToStatus(&appliedResource)),
				manifestSHA,
				serviceID,
			}})
}

func (in *DatabaseStore) ExpireHookComponents(serviceID string) error {
	conn, cancelFunc, err := in.take()
	if err != nil {
		return err
	}
	defer func() {
		in.pool.Put(conn)
		cancelFunc()
	}()

	return sqlitex.ExecuteTransient(conn, `DELETE FROM hook_component WHERE service_id = ?`,
		&sqlitex.ExecOptions{Args: []any{serviceID}})
}

func (in *DatabaseStore) Shutdown() error {
	in.mu.Lock()
	defer in.mu.Unlock()

	if in.pool != nil {
		if err := in.pool.Close(); err != nil {
			return err
		}
	}

	if in.storage == api.StorageFile && len(in.filePath) > 0 {
		if err := os.Remove(in.filePath); err != nil {
			return err
		}
	}

	return nil
}
