package common

import (
	"fmt"
	"time"

	cmap "github.com/orcaman/concurrent-map/v2"
	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/polly/containers"
	"github.com/samber/lo"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
)

const (
	cleanupAfter       = 3 * time.Hour
	cutoffProgressTime = 10 * time.Minute
)

var healthStatus cmap.ConcurrentMap[string, Progress]

var supportedProgressingKinds = containers.ToSet[schema.GroupVersionKind]([]schema.GroupVersionKind{
	{Group: "apps", Version: "v1", Kind: "DaemonSet"},
	{Group: "apps", Version: "v1", Kind: "StatefulSet"},
	{Group: "", Version: "v1", Kind: "PersistentVolumeClaim"},
})

func init() {
	healthStatus = cmap.New[Progress]()

	go func() {
		ticker := time.NewTicker(cleanupAfter)
		defer ticker.Stop()

		for range ticker.C {
			cleanupTime := time.Now().Add(-cleanupAfter)
			for k, v := range healthStatus.Items() {
				if v.PingTime.Before(cleanupTime) {
					healthStatus.Remove(k)
				}
			}
		}
	}()
}

type Progress struct {
	LastProgress time.Time
	PingTime     time.Time
}

func ToStatus(obj *unstructured.Unstructured) *console.ComponentState {
	state, _ := ToStatusWithMessage(obj)
	return state
}

// ToStatusWithMessage returns the component state together with the message of the health check that produced it.
func ToStatusWithMessage(obj *unstructured.Unstructured) (*console.ComponentState, string) {
	h, err := GetResourceHealth(obj)
	if err != nil {
		klog.ErrorS(err, "failed to get resource health status", "name", obj.GetName(), "namespace", obj.GetNamespace())
	}
	if h == nil {
		return nil, ""
	}

	switch h.Status {
	case HealthStatusDegraded:
		return lo.ToPtr(console.ComponentStateFailed), h.Message
	case HealthStatusHealthy:
		return lo.ToPtr(console.ComponentStateRunning), h.Message
	case HealthStatusPaused:
		return lo.ToPtr(console.ComponentStatePaused), h.Message
	default:
		return lo.ToPtr(console.ComponentStatePending), h.Message
	}
}

func ToComponentAttributes(obj *unstructured.Unstructured) *console.ComponentAttributes {
	synced := false
	state := ToStatus(obj)
	if state != nil {
		synced = true
	}
	gvk := obj.GroupVersionKind()

	return &console.ComponentAttributes{
		UID:       lo.ToPtr(string(obj.GetUID())),
		Group:     gvk.Group,
		Kind:      gvk.Kind,
		Namespace: obj.GetNamespace(),
		Name:      obj.GetName(),
		Version:   gvk.Version,
		Synced:    synced,
		State:     state,
	}
}

// GetResourceHealth returns the health of a k8s resource
func GetResourceHealth(obj *unstructured.Unstructured) (health *HealthStatus, err error) {
	if obj.GetDeletionTimestamp() != nil {
		healthStatus.Remove(convertObjectToString(obj))
		return &HealthStatus{
			Status:  HealthStatusProgressing,
			Message: "Pending deletion",
		}, nil
	}

	if healthCheck := GetHealthCheckFunc(obj.GroupVersionKind()); healthCheck != nil {
		if health, err = healthCheck(obj); err != nil {
			health = &HealthStatus{
				Status:  HealthStatusUnknown,
				Message: err.Error(),
			}
		}
	}

	if health == nil {
		health = &HealthStatus{
			Status: HealthStatusUnknown,
		}
	}

	if supportedProgressingKinds.Has(obj.GroupVersionKind()) {
		currentTime := time.Now()
		strObject := convertObjectToString(obj)
		if health.Status != HealthStatusProgressing {
			healthStatus.Remove(strObject)
			return health, nil
		}

		progressTime, ok := healthStatus.Get(strObject)
		if !ok {
			progressTime = Progress{
				LastProgress: currentTime,
			}
		}
		progressTime.PingTime = currentTime
		healthStatus.Set(strObject, progressTime)

		// mark as failed if it exceeds a threshold
		cutoffTime := time.Now().Add(-cutoffProgressTime)

		if progressTime.LastProgress.Before(cutoffTime) {
			health.Status = HealthStatusDegraded
		}

		return health, nil
	}

	return health, err
}

func convertObjectToString(obj *unstructured.Unstructured) string {
	return fmt.Sprintf("%s/%s/%s", obj.GetNamespace(), obj.GetName(), obj.GetObjectKind().GroupVersionKind())
}

// GetHealthCheckFunc returns built-in health check function or nil if health check is not supported
func GetHealthCheckFunc(gvk schema.GroupVersionKind) func(obj *unstructured.Unstructured) (*HealthStatus, error) {
	if IsLuaScriptValueForGVK(gvk) {
		return getLuaHealthConvertForGVK
	}

	if healthFunc := GetHealthCheckFuncByGroupVersionKind(gvk); healthFunc != nil {
		return healthFunc
	}

	// for the default Lua script, we want to return the Lua health convert function even if the GVK is not explicitly set
	if IsLuaScriptValueForGVK(schema.GroupVersionKind{}) {
		return getDefaultLuaHealthConvert
	}

	return GetOtherHealthStatus
}

func getLuaHealthConvertForGVK(obj *unstructured.Unstructured) (*HealthStatus, error) {
	return GetLuaHealthConvert(obj, GetLuaScriptForGVK(obj.GroupVersionKind()))
}

func getDefaultLuaHealthConvert(obj *unstructured.Unstructured) (*HealthStatus, error) {
	return GetLuaHealthConvert(obj, GetLuaScriptForGVK(schema.GroupVersionKind{}))
}
