package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

var errUnloaded = errors.New("launch agent is not loaded")

const unit = "zeroloop-executor.service"
const label = "com.zeroloop.executor"
const managed = "Managed by zeroloop-executor service"

type userService struct {
	platform, home, config string
	uid                    int
	call                   func(string, ...string) error
}

func serviceCommand(ctx context.Context, args []string, log io.Writer) int {
	if len(args) != 1 || !slices.Contains([]string{"install", "start", "stop", "restart", "status", "uninstall"}, args[0]) {
		fmt.Fprintln(log, "usage: zeroloop-executor service install|start|stop|restart|status|uninstall")
		return 2
	}
	home, err := os.UserHomeDir()
	if err != nil || os.Geteuid() == 0 {
		fmt.Fprintln(log, "Run as a non-root user with a home directory")
		return 1
	}
	s := userService{platform: runtime.GOOS, home: home, config: os.Getenv("XDG_CONFIG_HOME"), uid: os.Geteuid()}
	actionName := args[0]
	s.call = func(bin string, args ...string) error {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Stdout, cmd.Stderr = log, log
		if bin == "launchctl" && args[0] == "print" && actionName != "status" {
			cmd.Stdout, cmd.Stderr = nil, nil
			err := cmd.Run()
			var exit *exec.ExitError
			if errors.As(err, &exit) && (exit.ExitCode() == 113 || exit.ExitCode() == 3) {
				return errUnloaded
			}
			return err
		}
		return cmd.Run()
	}
	if err = s.manage(args[0]); err != nil {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
}
func (s userService) definition() (string, string, error) {
	if !filepath.IsAbs(s.home) || strings.ContainsAny(s.home, "\r\n\x00") {
		return "", "", errors.New("invalid home")
	}
	bin := filepath.Join(s.home, ".zeroloop-executor", "zeroloop-executor")
	switch s.platform {
	case "linux":
		config := s.config
		if !filepath.IsAbs(config) {
			config = filepath.Join(s.home, ".config")
		}
		arg := strconv.Quote(strings.ReplaceAll(bin, "%", "%%"))
		return filepath.Join(config, "systemd", "user", unit), fmt.Sprintf(`# %s
[Unit]
Description=ZeroLoop Executor
[Service]
Type=simple
ExecStart=:%s start
Restart=on-failure
RestartSec=5
KillMode=mixed
TimeoutStopSec=40
UMask=0077
[Install]
WantedBy=default.target
`, managed, arg), nil
	case "darwin":
		var b strings.Builder
		if err := xml.EscapeText(&b, []byte(bin)); err != nil {
			return "", "", err
		}
		return filepath.Join(s.home, "Library", "LaunchAgents", label+".plist"), fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!-- %s -->
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>start</string></array>
<key>EnvironmentVariables</key><dict><key>ZEROLOOP_SERVICE_LOG</key><string>1</string></dict>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>ThrottleInterval</key><integer>5</integer>
<key>ExitTimeOut</key><integer>40</integer>
<key>Umask</key><integer>63</integer>
</dict></plist>
`, managed, label, b.String()), nil
	}
	return "", "", errors.New("user services require Linux or macOS")
}

func (s userService) manage(action string) error {
	path, body, err := s.definition()
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	exists := err == nil
	if exists {
		if !info.Mode().IsRegular() {
			return errors.New("refusing unmanaged service path")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if string(raw) != body {
			return errors.New("refusing to change a modified service definition")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if action == "install" {
		for _, file := range []string{"connection.json", "zeroloop-executor"} {
			info, err := os.Stat(filepath.Join(s.home, ".zeroloop-executor", file))
			if err != nil || !info.Mode().IsRegular() || file == "zeroloop-executor" && info.Mode()&0111 == 0 {
				return errors.New("join the Executor before installing the service")
			}
		}
		if !exists {
			if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			f, err := os.CreateTemp(filepath.Dir(path), ".executor-*")
			if err != nil {
				return err
			}
			defer os.Remove(f.Name())
			_, err = f.WriteString(body)
			if err = errors.Join(err, f.Close()); err != nil {
				return err
			}
			if err = os.Link(f.Name(), path); err != nil {
				return err
			}
		}
	} else if !exists {
		if action == "uninstall" {
			return nil
		}
		return errors.New("service is not installed")
	}
	if s.platform == "linux" {
		ctl := func(args ...string) error { return s.call("systemctl", append([]string{"--user"}, args...)...) }
		switch action {
		case "install":
			if err = ctl("daemon-reload"); err != nil {
				return err
			}
			return ctl("enable", "--now", unit)
		case "uninstall":
			if err = ctl("disable", "--now", unit); err != nil {
				return err
			}
			if err = os.Remove(path); err != nil {
				return err
			}
			return ctl("daemon-reload")
		case "status":
			return ctl("--no-pager", "status", unit)
		default:
			return ctl(action, unit)
		}
	}
	domain := "gui/" + strconv.Itoa(s.uid)
	target := domain + "/" + label
	ctl := func(args ...string) error { return s.call("launchctl", args...) }
	if action == "status" {
		return ctl("print", target)
	}
	// bootout sends SIGTERM, unlike kickstart -k. An unloaded agent needs
	// bootstrap again before launchctl can start it.
	err = ctl("print", target)
	if err != nil && !errors.Is(err, errUnloaded) {
		return err
	}
	loaded := err == nil
	if loaded && (action == "restart" || action == "stop" || action == "uninstall") {
		if err = ctl("bootout", target); err != nil {
			return err
		}
		loaded = false
	}
	switch action {
	case "stop":
		return nil
	case "uninstall":
		return os.Remove(path)
	}
	if loaded {
		return ctl("kickstart", target)
	}
	return ctl("bootstrap", domain, path)
}

func lockExecutor(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "executor.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("cannot acquire executor lock (already running?): %w", err)
	}
	return f, nil
}

// launchd has no built-in file retention. Keep at most two private files.
type rollingLog struct {
	mu   sync.Mutex
	path string
}

const logSize = 4 << 20

func (l *rollingLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	if n > logSize {
		p = p[n-logSize:]
	}
	if info, err := os.Stat(l.path); err == nil && info.Size()+int64(len(p)) > logSize {
		if err = os.Rename(l.path, l.path+".1"); err != nil {
			return 0, err
		}
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	_, err = f.Write(p)
	return n, errors.Join(err, f.Close())
}
