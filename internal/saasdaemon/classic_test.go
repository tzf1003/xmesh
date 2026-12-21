package saasdaemon

import (
	"strings"
	"testing"
)

func TestClassicLoginTaskOwnershipAndTriggers(t *testing.T) {
	s := service{user: "S-1-5-21-1000"}
	const xml = `<Task xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task" version="1.2">
    <Triggers><LogonTrigger><Enabled>false</Enabled><UserId>S-1-5-21-1000</UserId></LogonTrigger></Triggers>
    <Principals><Principal id="CurrentUser"><UserId>S-1-5-21-1000</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals>
    <Settings><Enabled>true</Enabled></Settings>
    <Actions Context="CurrentUser"><Exec><Command>C:\Test App\xmesh-background.exe</Command><Arguments>serve --config C:\test\xmesh.yaml</Arguments></Exec></Actions></Task>`
	action, digest, err := s.classicTask(xml)
	if err != nil || action.Command != `C:\Test App\xmesh-background.exe` || len(digest) != 64 {
		t.Fatal("task lookup", err)
	}
	disabled := strings.Replace(xml, "<Settings><Enabled>true", "<Settings><Enabled>false", 1)
	if _, after, err := s.classicTask(disabled); err != nil || digest != after {
		t.Fatal("suspended task ownership", err)
	}
	for _, change := range [][2]string{
		{"LeastPrivilege", "HighestAvailable"}, {"InteractiveToken", "ServiceAccount"},
		{"S-1-5-21-1000", "S-1-5-21-2000"}, {"</Exec>", "</Exec><Exec/>"},
	} {
		if _, _, err := s.classicTask(strings.Replace(xml, change[0], change[1], 1)); err == nil {
			t.Fatal("foreign task accepted", change)
		}
	}
	if _, after, err := s.classicTask(strings.Replace(xml, "test\\xmesh.yaml", "other\\xmesh.yaml", 1)); err != nil || digest == after {
		t.Fatal("failed to detect change of configuration")
	}
	if _, after, err := s.classicTask(strings.Replace(xml, "</Exec>", `<WorkingDirectory>C:\other</WorkingDirectory></Exec>`, 1)); err != nil || digest == after {
		t.Fatal("failed to detect change of working directory")
	}
}
