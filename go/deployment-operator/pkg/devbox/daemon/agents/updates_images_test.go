package agents

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

func TestSaveImagesWritesEachOnceByName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ImagesDir)
	img := acp.SavedImage{Name: "abc.png", MimeType: "image/png", Data: []byte("png")}
	if err := saveImages(dir, []acp.SavedImage{img, img}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "abc.png")); err != nil || string(got) != "png" {
		t.Fatalf("saved %q, %v", got, err)
	}
	// content-addressed: an existing file is left as is
	if err := saveImages(dir, []acp.SavedImage{{Name: "abc.png", Data: []byte("other")}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "abc.png")); string(got) != "png" {
		t.Fatalf("rewrote an existing image: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("left %d files behind", len(entries))
	}
}
