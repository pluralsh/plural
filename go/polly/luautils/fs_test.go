package luautils

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	lua "github.com/yuin/gopher-lua"
)

func TestFSReadContainment(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "base")
	sibling := filepath.Join(root, "base-sibling")
	require.NoError(t, os.MkdirAll(filepath.Join(base, "dir"), 0755))
	require.NoError(t, os.MkdirAll(sibling, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(base, "dir", "file"), []byte("inside"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(sibling, "file"), []byte("outside"), 0644))
	require.NoError(t, os.Symlink("dir/file", filepath.Join(base, "inner-link")))
	require.NoError(t, os.Symlink(filepath.Join(sibling, "file"), filepath.Join(base, "file-link")))
	require.NoError(t, os.Symlink(sibling, filepath.Join(base, "dir-link")))

	cases := map[string]bool{
		"dir/file":             true,
		"dir/../dir/file":      true,
		"inner-link":           true,
		"../base-sibling/file": false,
		"file-link":            false,
		"dir-link/file":        false,
		"missing":              false,
	}

	for path, allowed := range cases {
		t.Run(path, func(t *testing.T) {
			l := NewLuaState(base)
			defer l.Close()
			l.SetGlobal("path", lua.LString(path))
			require.NoError(t, l.DoString(`content, err = require("fs").read(path)`))

			if allowed {
				assert.Equal(t, "inside", l.GetGlobal("content").String())
				return
			}
			assert.Equal(t, lua.LNil, l.GetGlobal("content"))
			assert.NotEqual(t, lua.LNil, l.GetGlobal("err"))
		})
	}
}
