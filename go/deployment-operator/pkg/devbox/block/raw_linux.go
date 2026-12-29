package block

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/dm"
)

// SlotDevices serves block volumes through device-mapper slots on the node, with e2fsprogs for the homes.
type SlotDevices struct {
	// DevRoot is where the node's /dev is mounted.
	DevRoot string
	// TempDir holds the mount points of homes being prepared. It should be private to the plugin.
	TempDir string
	// PrepareHome readies a mounted home for its owner. Defaults to PrepareHome.
	PrepareHome func(root string, owner Owner) error
}

func (s *SlotDevices) control() (*dm.Control, error) {
	return dm.Open(filepath.Join(s.DevRoot, "mapper/control"))
}

func (s *SlotDevices) Device(path string) (uint32, uint32, int64, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, 0, 0, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return 0, 0, 0, fmt.Errorf("%s isn't a block device", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, err
	}
	defer f.Close()
	var size uint64
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.BLKGETSIZE64, uintptr(unsafe.Pointer(&size))); errno != 0 {
		return 0, 0, 0, fmt.Errorf("reading the size of %s: %w", path, errno)
	}
	return unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev)), int64(size), nil
}

func (s *SlotDevices) Map(major, minor uint32, size int64) (dm.Device, error) {
	c, err := s.control()
	if err != nil {
		return dm.Device{}, err
	}
	defer c.Close()
	return dm.Map(c, major, minor, uint64(size)/512)
}

// Unmap flushes the slot's writes to the disk before freeing it, in case the hypervisor left any in the disk's
// cache.
func (s *SlotDevices) Unmap(slot dm.Device) error {
	c, err := s.control()
	if err != nil {
		return err
	}
	defer c.Close()
	d, err := c.Status(slot.Name)
	if err != nil {
		return err
	}
	if d.OpenCount > 0 {
		return fmt.Errorf("%s: %w", slot.Name, dm.ErrSlotBusy)
	}
	node := filepath.Join(s.DevRoot, strings.TrimPrefix(d.Node(), "/dev/"))
	if f, err := os.Open(node); err == nil {
		err = f.Sync()
		f.Close()
		if err != nil {
			return fmt.Errorf("flushing %s: %w", node, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return dm.Unmap(c, slot.Name)
}

func (s *SlotDevices) Prepare(node string, home Home) error {
	sb, err := probeHome(node)
	if err != nil {
		return err
	}
	format, err := formatHome(home, sb, func() (bool, error) { return signed(node) })
	if err != nil {
		return fmt.Errorf("%s: %w", node, err)
	}
	_, _, size, err := s.Device(node)
	if err != nil {
		return err
	}
	if homeReady(home, sb, size) {
		return nil
	}
	if format {
		if err := run("mkfs.ext4", "-q", "-F", "-m", "0", "-E", "nodiscard", "-U", home.UUID().String(), node); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp(s.TempDir, "home-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	if err := unix.Mount(node, dir, "ext4", unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		return fmt.Errorf("mounting %s: %w", node, err)
	}
	mounted := true
	defer func() {
		if mounted {
			_ = unix.Unmount(dir, 0)
		}
	}()
	// Grows the filesystem to a disk that grew since, online; a no-op otherwise.
	if err := run("resize2fs", node); err != nil {
		return err
	}
	prepare := s.PrepareHome
	if prepare == nil {
		prepare = PrepareHome
	}
	if err := prepare(dir, home.Owner); err != nil {
		return err
	}
	if err := (BindMounter{}).Sync(dir); err != nil {
		return err
	}
	mounted = false
	if err := unix.Unmount(dir, 0); err != nil {
		return fmt.Errorf("unmounting %s: %w", dir, err)
	}
	return nil
}

func probeHome(node string) (extSuperblock, error) {
	f, err := os.Open(node)
	if err != nil {
		return extSuperblock{}, err
	}
	defer f.Close()
	head := make([]byte, homeProbeSize)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return extSuperblock{}, fmt.Errorf("reading %s: %w", node, err)
	}
	return readSuperblock(head[:n]), nil
}

// signed is whether blkid finds a filesystem, partition table or any other signature it knows on node. Its exit
// status is 2 when it finds none.
func signed(node string) (bool, error) {
	out, err := exec.Command("blkid", "-p", node).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 2:
		return false, nil
	}
	return false, fmt.Errorf("blkid -p %s: %w: %s", node, err, bytes.TrimSpace(out))
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}
