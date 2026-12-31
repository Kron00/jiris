// Command checksetup says if the recorder will take the first settings of a stick. build.sh runs it.
// On the PC it would be too late: the recorder puts a wrong file aside, and starts without cameras.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Kron00/jiris/internal/api"
	"github.com/Kron00/jiris/internal/store"
)

func main() {
	if err := check(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
}

// check runs the same code as the first start of the recorder, with a copy and an empty database.
func check(file string) error {
	text, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	folder, err := os.MkdirTemp("", "jiris-setup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	db, err := store.Open(filepath.Join(folder, "jiris.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	file = filepath.Join(folder, "setup.json")
	if err := os.WriteFile(file, text, 0o600); err != nil {
		return err
	}
	if err := (&api.Server{Store: db, BoxName: "jiris"}).First(context.Background(), file); err != nil {
		return err
	}
	if _, err := os.Stat(file + ".wrong"); err == nil {
		return fmt.Errorf("the recorder would not take the settings. See the reason above") // copy: placeholder
	}
	return nil
}
