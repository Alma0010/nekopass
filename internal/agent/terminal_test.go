package agent

import "testing"

func TestTerminalLoopbackOnly(t *testing.T) {
	for _, port := range []string{"", "0", "-1", "65536", "127.0.0.2:22", "22/path", "tcp"} {
		if terminalAddress("https://panel:443", port) != "" {
			t.Fatal(port)
		}
	}
	if terminalAddress("http://panel:80", "22") != "" || terminalAddress("https://panel:443", "2222") != "127.0.0.1:2222" {
		t.Fatal("endpoint policy")
	}
}
