package saaswire

import "testing"

func TestConnectorContract(t *testing.T) {
	for _, action := range []string{"connector.status", "connector.enable", "connector.disable", "connector.reauthorize", "connector.diagnose", "connector.other"} {
		for _, raw := range []string{`{}`, `null`, `[]`, `{"scope":"*"}`, `{"token":"secret"}`, `{"state":1,"state":2}`} {
			if (ParseConnector(Command{Action: action, Input: []byte(raw)}) != nil) != (action != "connector.other" && raw == "{}") {
				t.Fatal(action, raw)
			}
		}
	}
	const tenant = "t-abcdefabcdef"
	for _, suffix := range []string{"start", "poll", "callback", "poll/", "../start", "poll?x"} {
		p := "/v1/connector/" + tenant + "/" + suffix
		ok := suffix == "start" || suffix == "poll"
		if IsConnectorDevicePath(p, tenant) != ok || IsConnectorDevicePath(p, "") != ok || IsConnectorDevicePath(p, "t-aaaaaaaaaaaa") {
			t.Fatal(p)
		}
	}
}
