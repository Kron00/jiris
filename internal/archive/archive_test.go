package archive

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Kron00/jiris/internal/archive/nas"
	"github.com/Kron00/jiris/internal/model"
)

func TestANAS(t *testing.T) {
	server := nas.Start(t)
	settings := &model.ArchiveSettings{URL: server.URL + "/cameras/house", Username: nas.Username, Password: "wrong"}
	a := &Archive{Settings: func(context.Context) (*model.ArchiveSettings, error) { return settings, nil }}
	ctx := t.Context()
	data := bytes.Repeat([]byte("0123456789abcdef"), 200_000)
	local := filepath.Join(t.TempDir(), "a.mp4")
	if err := os.WriteFile(local, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Put(ctx, "door/2027-01-01/12/a.mp4", local); err == nil {
		t.Fatal("a wrong password works")
	}
	if err, _ := a.Problem(); err == nil {
		t.Fatal("nobody hears of the wrong password")
	}
	repaired := *settings
	repaired.Password = nas.Password
	settings = &repaired // works at once, without the rest after a failure
	for range 2 {        // again after a cut
		if err := a.Put(ctx, "door/2027-01-01/12/a.mp4", local); err != nil {
			t.Fatal(err)
		}
	}
	if err, _ := a.Problem(); err != nil {
		t.Fatal(err)
	}
	there, err := os.ReadFile(filepath.Join(server.Folder, "cameras/house/door/2027-01-01/12/a.mp4"))
	if err != nil || !bytes.Equal(there, data) {
		t.Fatal(len(there), err)
	}
	file, err := a.Open(ctx, "door/2027-01-01/12/a.mp4")
	if err != nil {
		t.Fatal(err)
	}
	piece := make([]byte, 6)
	if _, err := file.ReadAt(piece, 1_000_010); err != nil || string(piece) != "abcdef" {
		t.Fatal(string(piece), err)
	}
	if size, err := file.Seek(0, io.SeekEnd); err != nil || size != int64(len(data)) {
		t.Fatal(size, err)
	}
	file.Close()
	if total, used, err := a.Space(ctx); err != nil || total < 1e9 || used <= 0 || used > total {
		t.Fatal(total, used, err)
	}

	server.Stop()
	if _, err := a.Open(ctx, "door/2027-01-01/12/a.mp4"); err == nil {
		t.Fatal("a NAS that is off answers")
	}
	server.Run()
	a.retry = a.retry.Add(-again)
	if _, err := a.Open(ctx, "door/nothing.mp4"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.Remove(ctx, "door/2027-01-01/12/a.mp4"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(server.Folder, "cameras/house/door/2027-01-01")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the empty folders are still there", err)
	}
	settings = nil
	if err := a.Remove(ctx, "x"); !errors.Is(err, ErrOff) {
		t.Fatal(err)
	}
}
