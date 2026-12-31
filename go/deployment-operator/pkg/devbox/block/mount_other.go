//go:build !linux

package block

import (
	"errors"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/dm"
)

// BindMounter mounts with the mount system call, which only Linux has.
type BindMounter struct{}

var errNoBindMounts = errors.New("bind mounts need Linux")

func (BindMounter) Bind(string, string, bool) error { return errNoBindMounts }
func (BindMounter) Unmount(string) error            { return errNoBindMounts }
func (BindMounter) IsMounted(string) (bool, error)  { return false, errNoBindMounts }
func (BindMounter) Sync(string) error               { return errNoBindMounts }

// SlotDevices serves block volumes through device-mapper slots, which only Linux has.
type SlotDevices struct {
	DevRoot     string
	TempDir     string
	PrepareHome func(root string, owner Owner) error
}

func (*SlotDevices) Device(string) (uint32, uint32, int64, error) { return 0, 0, 0, errNoBindMounts }
func (*SlotDevices) Map(uint32, uint32, int64) (dm.Device, error) {
	return dm.Device{}, errNoBindMounts
}
func (*SlotDevices) Unmap(dm.Device) error      { return errNoBindMounts }
func (*SlotDevices) Prepare(string, Home) error { return errNoBindMounts }
