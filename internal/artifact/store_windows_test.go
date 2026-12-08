//go:build windows

package artifact

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// an endpoint scanner holds the staged directory open while it weighs the
// freshly written files (#9467): the version commit is refused with
// "Access is denied" until it lets go, and the commit waits it out instead
// of giving up and leaving the empty artifact folder behind
func TestPublishWaitsOutAHolderOnTheStagedDir(t *testing.T) {
	sandbox(t)
	// enough files beside the page that the staged dir is there to hold
	// before the commit renames it
	files := map[string][]byte{}
	for i := 0; i < 200; i++ {
		files[fmt.Sprintf("f%03d.html", i)] = []byte("<p>hello</p>")
	}
	held := make(chan bool, 1)
	go func() {
		// hold the staged dir the moment it appears, the way the scanner
		// holds it: an open handle that doesn't share delete
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			dirs, err := os.ReadDir(Dir())
			if err != nil {
				continue
			}
			for _, d := range dirs {
				arts, err := os.ReadDir(filepath.Join(Dir(), d.Name()))
				if err != nil {
					continue
				}
				for _, e := range arts {
					if !strings.HasPrefix(e.Name(), ".v") {
						continue
					}
					name, err := syscall.UTF16PtrFromString(filepath.Join(Dir(), d.Name(), e.Name()))
					if err != nil {
						continue
					}
					h, err := syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
					if err != nil {
						continue // gone already
					}
					held <- true
					time.Sleep(300 * time.Millisecond)
					syscall.CloseHandle(h)
					return
				}
			}
		}
		held <- false
	}()
	page := "<!doctype html><title>held</title><p>one"
	a, err := PublishPage(Publish{Page: []byte(page), Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if !<-held {
		t.Fatal("did not catch the staged dir to hold; the write window was too short")
	}
	if a.Latest().N != 1 || read(t, a.ID, 1, "") != page {
		t.Fatalf("made %+v", a)
	}
}
