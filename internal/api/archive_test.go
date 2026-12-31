package api

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/archive"
	"github.com/Kron00/jiris/internal/archive/nas"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/testcam"
)

func files(t *testing.T, folder string) (n int) {
	t.Helper()
	filepath.WalkDir(folder, func(path string, _ os.DirEntry, _ error) error {
		if strings.HasSuffix(path, ".mp4") && !strings.Contains(path, "/exports/") {
			n++
		}
		return nil
	})
	return n
}

func TestOldRecordingsLiveOnTheNAS(t *testing.T) {
	server := nas.Start(t)
	b, cam := newBox(t), testcam.Start(t, "libx264", false)
	owner := b.owner()
	b.manager.Archive = &archive.Archive{Settings: func(ctx context.Context) (*model.ArchiveSettings, error) {
		s, err := b.server.Settings(ctx)
		return s.Storage.Archive, err
	}}
	text := b.want(200, owner, "PATCH", "/settings", object{"storage": object{"archive": object{"url": server.URL + "/cameras/house", "username": nas.Username, "password": nas.Password}}}, nil)
	if strings.Contains(text, nas.Password) || !strings.Contains(text, `"after_hours":24`) {
		t.Fatal(text)
	}
	b.want(422, owner, "PATCH", "/settings", object{"storage": object{"archive": object{"url": "smb://me:secret@192.0.2.1/x"}}}, nil)
	var made struct{ ID string }
	b.want(201, owner, "POST", "/cameras", object{"name": "Yard", "username": testcam.Username, "password": testcam.Password, "main": object{"url": cam.URL}}, &made)
	started := time.Now().UTC()
	for files(t, b.folder) < 4 {
		if time.Since(started) > 30*time.Second {
			t.Fatal("no recordings")
		}
		time.Sleep(200 * time.Millisecond)
	}
	b.want(200, owner, "PATCH", "/cameras/"+made.ID, object{"enabled": false}, nil) // ends the last file
	time.Sleep(500 * time.Millisecond)
	here := files(t, b.folder)

	settings, err := b.server.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	empty, full := func() (float64, error) { return 10, nil }, func() (float64, error) { return 92, nil }
	if err := b.manager.Move(t.Context(), settings.Storage, empty); err != nil || files(t, b.folder) != here {
		t.Fatal("new files moved", err)
	}
	server.Stop()
	if err := b.manager.Move(t.Context(), settings.Storage, full); err == nil || files(t, b.folder) != here {
		t.Fatal("the NAS is off, but files are gone", err)
	}
	var system struct{ Problems []Problem }
	b.want(200, owner, "GET", "/system", nil, &system)
	if len(system.Problems) == 0 || system.Problems[0].Code != "archive" {
		t.Fatalf("%+v", system)
	}
	server.Run()
	b.want(200, owner, "PATCH", "/settings", object{"storage": object{"archive": object{"url": server.URL + "/cameras/house/"}}}, nil) // so that it tries again now
	if settings, err = b.server.Settings(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The disk of the box gets full, so files move before their time.
	if err := b.manager.Move(t.Context(), settings.Storage, full); err != nil {
		t.Fatal(err)
	}
	if left, there := files(t, b.folder), files(t, server.Folder); left != 0 || there != here {
		t.Fatal(left, "files here,", there, "files there, before:", here)
	}

	// All of it works as before.
	from, to := started.Add(-time.Second).Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)
	path := "/cameras/" + made.ID + "/recording/"
	list := b.want(200, owner, "GET", path+"index.m3u8?from="+from+"&to="+to, nil, nil)
	name := ""
	for line := range strings.Lines(list) {
		if strings.HasPrefix(line, "file/") {
			name = strings.TrimSpace(line)
		}
	}
	if video := b.want(200, owner, "GET", path+name, nil, nil); len(video) < 10_000 || !strings.Contains(video[:40], "ftyp") {
		t.Fatal(len(video))
	}
	at := started.Add(5 * time.Second).Format(time.RFC3339Nano)
	if w, _ := b.picture(owner, "/cameras/"+made.ID+"/snapshot?at="+url.QueryEscape(at)); w != 640 {
		t.Fatal("no picture from the NAS", w)
	}
	var e model.Export
	b.want(202, owner, "POST", "/exports", object{"camera_id": made.ID, "from": started.Add(2 * time.Second), "to": started.Add(8 * time.Second)}, &e)
	for deadline := time.Now().Add(20 * time.Second); e.State == "working" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		b.want(200, owner, "GET", "/exports/"+e.ID, nil, &e)
	}
	if e.State != "ready" || e.Bytes < 10_000 {
		t.Fatalf("%+v", e)
	}
	if left, _ := filepath.Glob(filepath.Join(b.folder, "exports", "*.files")); len(left) > 0 {
		t.Fatal(left)
	}

	// Cleaning reaches the NAS, and a full disk here deletes nothing there.
	if err := b.manager.Clean(t.Context(), 5, nil, func() (float64, error) { return 99, nil }); err != nil || files(t, server.Folder) != here {
		t.Fatal(files(t, server.Folder), err)
	}
	b.want(204, owner, "DELETE", "/cameras/"+made.ID+"?recordings=true", nil, nil)
	if n := files(t, server.Folder); n != 0 {
		t.Fatal(n, "files are still on the NAS")
	}
}
