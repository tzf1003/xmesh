package saasci

import (
	"bytes"
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"

	"github.com/tzf1003/xmesh/internal/atomicfile"
)

const (
	giteaConfigName = "gitea-runner.yaml"
	giteaRootName   = "gitea-root.pem"
)

// Runner 6 emits a structured start event, but its final result is available
// to the post-task hook, not the normal info log. Keep the hook independent
// of repository contents, PATH and user-supplied job names.
const giteaHook = "#!/bin/sh\nprintf 'xmesh-result %s %s\\n' \"$GITEA_TASK_ID\" \"$GITEA_JOB_RESULT\"\n"
const giteaWindowsHook = "@echo off\r\necho xmesh-result %GITEA_TASK_ID% %GITEA_JOB_RESULT%\r\n"

func giteaFile(dir, name string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(dir, ".gitea-*")
	if err != nil {
		return errState
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err != nil || closeErr != nil || atomicfile.Replace(f.Name(), filepath.Join(dir, name)) != nil {
		return errState
	}
	return nil
}

func giteaConfig(in request, dir string) error {
	if !realDir(dir) {
		return errState
	}
	certs, err := giteaCA()
	if err != nil {
		return err
	}
	script, body := "gitea-result.sh", giteaHook
	if runtime.GOOS == "windows" && in.Mode == "host" {
		script, body = "gitea-result.cmd", giteaWindowsHook
	}
	if err := giteaFile(dir, script, []byte(body), 0700); err != nil {
		return err
	}
	runner := map[string]any{
		"capacity":                 1,
		"post_task_script":         "./" + script,
		"post_task_script_timeout": "5s",
		"shutdown_timeout":         "10s",
	}
	if len(certs) > 0 {
		var buf bytes.Buffer
		for _, c := range certs {
			if err := pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}); err != nil {
				return errState
			}
		}
		if err := giteaFile(dir, giteaRootName, buf.Bytes(), 0600); err != nil {
			return err
		}
		runner["ca_file"] = giteaRootName
	}
	return saveJSON(dir, giteaConfigName, map[string]any{
		"runner": runner,
		"cache":  map[string]bool{"enabled": false},
	})
}
