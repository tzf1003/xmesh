package saasdaemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/filelock"
)

func (s service) path() string {
	ext := ".service"
	if s.platform == "darwin" {
		ext = ".plist"
	}
	return filepath.Join(s.directory, s.name+ext)
}

// Include the service identity and content digest so a different executable
// path can be installed while preserving hand-edited or unrelated files.
func (s service) header(body []byte) string {
	marker := fmt.Sprintf("XMesh %s %x", s.name, sha256.Sum256(body))
	if s.platform == "darwin" {
		return "<!-- " + marker + " -->\n"
	}
	return "# " + marker + "\n"
}

func (s service) definition() []byte {
	var body []byte
	if s.platform == "darwin" {
		var args bytes.Buffer
		for _, arg := range []string{s.executable, "connector", "run", "--server", s.origin} {
			args.WriteString("<string>")
			_ = xml.EscapeText(&args, []byte(arg))
			args.WriteString("</string>\n")
		}
		body = fmt.Appendf(nil, `<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array>
%s</array>
<key>EnvironmentVariables</key><dict>
<key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin:/usr/local/bin</string>
</dict>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ThrottleInterval</key><integer>10</integer>
</dict></plist>
`, s.name, args.String())
	} else {
		// The ':' prefix disables environment expansion. Unit specifiers and
		// quoted words still need systemd's own escaping rules.
		path := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s.executable)
		body = fmt.Appendf(nil, `[Unit]
Description=XMesh SaaS Connector

[Service]
Type=exec
ExecStart=:"%s" connector run --server %s
Restart=always
RestartSec=10s

[Install]
WantedBy=default.target
`, path, s.origin)
	}
	return append([]byte(s.header(body)), body...)
}

func (s service) installed() ([]byte, error) {
	st, err := os.Lstat(s.path())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, errFile
	}
	if !st.Mode().IsRegular() || st.Size() > 128<<10 {
		return nil, errOther
	}
	data, err := atomicfile.ReadFile(s.path())
	if err != nil {
		return nil, errFile
	}
	first, body, ok := bytes.Cut(data, []byte("\n"))
	if !ok || string(first)+"\n" != s.header(body) {
		return nil, errOther
	}
	return data, nil
}

func (s service) publish(data []byte, replace bool) error {
	f, err := os.CreateTemp(s.directory, ".xmesh-*")
	if err != nil {
		return errFile
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if f.Close() != nil || err != nil {
		return errFile
	}
	if replace {
		err = atomicfile.Replace(f.Name(), s.path())
	} else {
		err = atomicfile.Create(f.Name(), s.path())
	}
	if err != nil {
		return errFile
	}
	return nil
}

func (s service) userService(ctx context.Context, op operation) (bool, error) {
	if op == status {
		_, running, err := s.query(ctx)
		return running, err
	}
	if op == enable {
		if os.MkdirAll(s.directory, 0700) != nil {
			return false, errFile
		}
	} else if _, err := os.Lstat(s.path()); os.IsNotExist(err) {
		return false, nil
	}
	lock, err := filelock.Acquire(ctx, filepath.Join(s.directory, "."+s.name+".lock"))
	if err != nil {
		return false, errFile
	}
	defer lock.Close()
	old, err := s.installed()
	if err != nil || op == disable && old == nil {
		return false, err
	}
	loaded, running, err := s.query(ctx)
	if err != nil {
		return false, err
	}
	if loaded && old == nil {
		return false, errOther
	}
	if op == disable {
		return false, s.uninstall(ctx, loaded)
	}
	data := s.definition()
	changed := !bytes.Equal(old, data)
	if changed {
		if err := s.publish(data, old != nil); err != nil {
			return false, err
		}
	}
	if err := s.start(ctx, loaded, running, changed); err != nil {
		if changed {
			// A failed initial install must not schedule a later login start.
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if old == nil {
				if s.platform == "linux" {
					_ = s.command(cleanup, "--user", "disable", "--now", s.name+".service")
				}
				if os.Remove(s.path()) != nil {
					return false, errFile
				}
			} else if s.publish(old, true) != nil {
				return false, errFile
			}
		}
		return false, err
	}
	return false, nil
}

func (s service) command(ctx context.Context, args ...string) error {
	if _, err := s.run(ctx, s.tool, "", args...); err != nil {
		return errService
	}
	return nil
}

func (s service) start(ctx context.Context, loaded, running, changed bool) error {
	if s.platform == "linux" {
		if err := s.command(ctx, "--user", "daemon-reload"); err != nil {
			return err
		}
		unit := s.name + ".service"
		if err := s.command(ctx, "--user", "enable", "--now", unit); err != nil {
			return err
		}
		if changed && running {
			return s.command(ctx, "--user", "restart", unit)
		}
		return nil
	}
	domain := "gui/" + s.user
	target := domain + "/" + s.name
	if loaded && changed {
		if err := s.command(ctx, "bootout", target); err != nil {
			return err
		}
		loaded = false
	}
	if err := s.command(ctx, "enable", target); err != nil {
		return err
	}
	if !loaded {
		return s.command(ctx, "bootstrap", domain, s.path())
	}
	if !running {
		return s.command(ctx, "kickstart", target)
	}
	return nil
}

func (s service) uninstall(ctx context.Context, loaded bool) error {
	if s.platform == "linux" {
		if err := s.command(ctx, "--user", "disable", "--now", s.name+".service"); err != nil {
			return err
		}
	} else if loaded {
		if err := s.command(ctx, "bootout", "gui/"+s.user+"/"+s.name); err != nil {
			return err
		}
	}
	if os.Remove(s.path()) != nil {
		return errFile
	}
	if s.platform == "linux" {
		return s.command(ctx, "--user", "daemon-reload")
	}
	return nil
}

// query distinguishes a service that can be started from one that is running.
func (s service) query(ctx context.Context) (loaded, running bool, err error) {
	if s.platform == "darwin" {
		out, err := s.run(ctx, s.tool, "", "print", "gui/"+s.user+"/"+s.name)
		if err != nil {
			var exit interface{ ExitCode() int }
			if errors.As(err, &exit) && exit.ExitCode() == 113 { // launchd service not found
				return false, false, nil
			}
			return false, false, errService
		}
		for line := range strings.SplitSeq(out, "\n") {
			if state, ok := strings.CutPrefix(strings.TrimSpace(line), "state = "); ok {
				return true, state == "running", nil
			}
		}
	} else {
		out, err := s.run(ctx, s.tool, "", "--user", "show", "--property=LoadState,ActiveState", s.name+".service")
		var load, active string
		for line := range strings.SplitSeq(out, "\n") {
			key, value, _ := strings.Cut(line, "=")
			switch key {
			case "LoadState":
				load = value
			case "ActiveState":
				active = value
			}
		}
		if load == "not-found" && active == "inactive" {
			return false, false, nil
		}
		if err == nil && load != "" && active != "" {
			return true, active == "active" || active == "reloading", nil
		}
	}
	return false, false, errService
}
