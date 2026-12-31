// Package archive keeps old recordings on a NAS, in a folder that it shares with SMB. It is not a mount:
// a NAS that hangs could otherwise block every program that looks at the folder, and a mount needs root.
package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/model"
	smb2 "github.com/cloudsoda/go-smb2"
)

// ErrOff says that the owner has set no archive.
var ErrOff = errors.New("there is no archive")

// again is how long the archive rests after it failed, so that a NAS that is off costs no time.
const again = 30 * time.Second

// Archive is safe for several goroutines.
type Archive struct {
	// Settings of the owner. nil: no archive.
	Settings func(context.Context) (*model.ArchiveSettings, error)

	dialing sync.Mutex // one connection at a time. Not the mutex below: Problem must not wait for a slow NAS
	mutex   sync.Mutex
	open    *connection
	failed  error
	since   time.Time // when it failed first
	retry   time.Time
	last    model.ArchiveSettings
}

type connection struct {
	settings model.ArchiveSettings
	session  *smb2.Session
	share    *smb2.Share
	folder   string
}

func (c *connection) close() {
	// A NAS that is gone does not answer a goodbye either.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c.share.WithContext(ctx).Umount()
	c.session.WithContext(ctx).Logoff()
}

// File is a recording that is open for reading.
type File interface {
	io.ReadSeekCloser
	io.ReaderAt
}

func dial(ctx context.Context, s model.ArchiveSettings) (*connection, error) {
	u, err := url.Parse(s.URL)
	if err != nil {
		return nil, err
	}
	name, folder, _ := strings.Cut(strings.Trim(u.Path, "/"), "/")
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "445")
	}
	domain, user, ok := strings.Cut(s.Username, `\`)
	if !ok {
		domain, user = "", s.Username
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, err
	}
	// The login is signed, so nobody in between can change what comes after it.
	session, err := (&smb2.Dialer{Negotiator: smb2.Negotiator{RequireMessageSigning: true}, Initiator: &smb2.NTLMInitiator{User: user, Password: s.Password, Domain: domain}}).DialConn(ctx, conn, host)
	if err != nil {
		conn.Close()
		return nil, err
	}
	share, err := session.WithContext(ctx).Mount(name)
	if err != nil {
		session.Logoff()
		return nil, err
	}
	return &connection{s, session, share.WithContext(context.Background()), folder}, nil
}

func (c *connection) fits(s *model.ArchiveSettings) bool {
	return s != nil && c.settings.URL == s.URL && c.settings.Username == s.Username && c.settings.Password == s.Password
}

// connect gives the connection that is open, or makes one.
func (a *Archive) connect(ctx context.Context) (*connection, error) {
	settings, err := a.Settings(ctx)
	if err != nil {
		return nil, err
	}
	a.dialing.Lock()
	defer a.dialing.Unlock()
	a.mutex.Lock()
	if a.open != nil && !a.open.fits(settings) {
		go a.open.close()
		a.open = nil
	}
	if settings == nil {
		a.failed = nil
	} else if login := (model.ArchiveSettings{URL: settings.URL, Username: settings.Username, Password: settings.Password}); a.last != login { // the owner may have repaired it
		a.last, a.retry = login, time.Time{}
	}
	open, failed, wait := a.open, a.failed, time.Now().Before(a.retry)
	a.mutex.Unlock()
	switch {
	case settings == nil:
		return nil, ErrOff
	case open != nil:
		return open, nil
	case failed != nil && wait:
		return nil, failed
	}
	open, err = dial(ctx, *settings)
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if err != nil {
		return nil, a.fail(err)
	}
	a.open = open
	return open, nil
}

// use runs work with the share. After an error of the connection the next one makes a new one.
func (a *Archive) use(ctx context.Context, work func(share *smb2.Share, folder string) error) error {
	c, err := a.connect(ctx)
	if err != nil {
		return err
	}
	err = work(c.share.WithContext(ctx), c.folder)
	a.mutex.Lock()
	defer a.mutex.Unlock()
	var answer *smb2.ResponseError
	switch {
	case err == nil:
		a.failed = nil
	case errors.Is(err, os.ErrNotExist) || ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled):
	case errors.As(err, &answer): // it answers, so the connection is good
		return a.fail(err)
	default:
		if a.open == c {
			a.open = nil
			go c.close()
		}
		return a.fail(err)
	}
	return err
}

// fail remembers a failure. The mutex is locked.
func (a *Archive) fail(err error) error {
	if a.failed == nil {
		a.since = time.Now()
		slog.Error("the archive does not work", "error", err)
	}
	a.failed, a.retry = fmt.Errorf("the archive: %w", err), time.Now().Add(again)
	return a.failed
}

// Problem says what is wrong now, and since when. nil: nothing.
func (a *Archive) Problem() (error, time.Time) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	return a.failed, a.since
}

// Put copies a file. The name is there only when the file is whole.
func (a *Archive) Put(ctx context.Context, name, from string) error {
	file, err := os.Open(from)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	return a.use(ctx, func(share *smb2.Share, folder string) error {
		target := path.Join(folder, name)
		if err := share.MkdirAll(path.Dir(target), 0o750); err != nil {
			return err
		}
		part := target + ".part"
		out, err := share.Create(part)
		if err != nil {
			return err
		}
		n, err := io.CopyBuffer(struct{ io.Writer }{out}, struct{ io.Reader }{file}, make([]byte, 1<<20))
		if err := errors.Join(err, out.Sync(), out.Close()); err != nil {
			share.Remove(part)
			return err
		}
		if n != info.Size() {
			share.Remove(part)
			return fmt.Errorf("copied %d of %d bytes", n, info.Size())
		}
		if err := share.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) { // of a try that was cut off
			return err
		}
		return share.Rename(part, target)
	})
}

// Open opens a file for reading, until ctx ends.
func (a *Archive) Open(ctx context.Context, name string) (File, error) {
	var file File
	err := a.use(ctx, func(share *smb2.Share, folder string) (err error) {
		f, err := share.Open(path.Join(folder, name))
		if err == nil {
			file = f
		}
		return err
	})
	return file, err
}

// Remove deletes a file, and its folders when they are empty. No file is no error.
func (a *Archive) Remove(ctx context.Context, name string) error {
	return a.use(ctx, func(share *smb2.Share, folder string) error {
		target := path.Join(folder, name)
		if err := share.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for range 2 { // the hour, and then the day
			target = path.Dir(target)
			if list, err := share.ReadDir(target); err != nil || len(list) > 0 {
				break
			}
			share.Remove(target)
		}
		return nil
	})
}

// Space says how large the disk of the NAS is, and how much of it is used, in bytes.
func (a *Archive) Space(ctx context.Context) (total, used int64, err error) {
	err = a.use(ctx, func(share *smb2.Share, folder string) error {
		if err := share.MkdirAll(folder, 0o750); folder != "" && err != nil {
			return err
		}
		fs, err := share.Statfs(folder)
		if err != nil {
			return err
		}
		block := int64(fs.BlockSize())
		total = int64(fs.TotalBlockCount()) * block
		used = total - int64(fs.AvailableBlockCount())*block
		return nil
	})
	return total, used, err
}
