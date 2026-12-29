package main

import (
	"context"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestServiceManagement(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "user % & space")
			dir := filepath.Join(home, ".zeroloop-executor")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"zeroloop-executor", "connection.json", "key.pem"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			loaded := false
			s := userService{platform: platform, home: home, uid: 501, call: func(bin string, args ...string) error {
				calls = append(calls, strings.Join(append([]string{bin}, args...), " "))
				switch args[0] {
				case "print":
					if !loaded {
						return errUnloaded
					}
				case "bootstrap":
					loaded = true
				case "bootout":
					loaded = false
				}
				return nil
			}}
			for _, action := range []string{"install", "install", "status", "stop", "start", "restart", "uninstall", "uninstall"} {
				if err := s.manage(action); err != nil {
					t.Fatal(action, err)
				}
			}
			path, body, err := s.definition()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(path); !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if _, err = os.Stat(filepath.Join(dir, "key.pem")); err != nil {
				t.Fatal(err)
			}
			all := strings.Join(calls, "\n")
			if platform == "linux" {
				if !strings.Contains(all, "systemctl --user enable --now "+unit) || !strings.Contains(body, "%%") {
					t.Fatal(all, body)
				}
			} else {
				var v struct {
					XMLName xml.Name `xml:"plist"`
				}
				if loaded || xml.Unmarshal([]byte(body), &v) != nil || !strings.Contains(all, "launchctl bootstrap gui/501 ") {
					t.Fatal(all, body)
				}
			}
			if err = os.WriteFile(path, []byte("custom"), 0600); err != nil {
				t.Fatal(err)
			}
			if s.manage("uninstall") == nil || s.manage("install") == nil {
				t.Fatal("accepted unmanaged definition")
			}
		})
	}
}
func TestServiceLockAndRotation(t *testing.T) {
	dir := t.TempDir()
	f, err := lockExecutor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = lockExecutor(dir); err == nil {
		t.Fatal("duplicate executor")
	}
	f.Close()
	f, err = lockExecutor(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	l := rollingLog{path: filepath.Join(dir, "log")}
	if err = os.WriteFile(l.path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Truncate(l.path, logSize); err != nil {
		t.Fatal(err)
	}
	if _, err = l.Write([]byte("next")); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(l.path + ".1"); err != nil {
		t.Fatal(err)
	}
}
func TestServiceGracefulShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, stop := context.WithCancel(t.Context())
		defer stop()
		err := runConnection(parent, nil, func(ctx context.Context, drain <-chan struct{}) error {
			stop()
			<-drain
			if ctx.Err() != nil {
				t.Fatal("did not drain")
			}
			time.Sleep(31 * time.Second)
			return ctx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
