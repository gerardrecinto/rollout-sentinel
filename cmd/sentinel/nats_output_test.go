package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeNATS answers just enough of the NATS protocol for a client to connect and publish.
// The channel gets the subject of every event that arrives.
func fakeNATS(t *testing.T) (string, <-chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	subjects := make(chan string, 16)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				fmt.Fprint(c, "INFO {\"server_id\":\"fake\",\"version\":\"2.10.0\",\"proto\":1,\"max_payload\":1048576}\r\n")
				lines := bufio.NewScanner(c)
				for lines.Scan() {
					f := strings.Fields(lines.Text())
					switch {
					case len(f) > 0 && f[0] == "PING":
						fmt.Fprint(c, "PONG\r\n")
					case len(f) > 1 && f[0] == "PUB":
						subjects <- f[1]
					}
				}
			}()
		}
	}()
	return "nats://" + l.Addr().String(), subjects
}

func TestCheckWithNATS(t *testing.T) {
	url, subjects := fakeNATS(t)
	stdout, stderr, err := runCLI("check", "--demo", "--json", "--nats-url", url)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if !json.Valid([]byte(stdout)) {
		t.Errorf("stdout is not valid JSON:\n%.120s", stdout)
	}
	select {
	case got := <-subjects:
		if got != "rollout-sentinel.retail-checkout-api.step" {
			t.Errorf("published to %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("the command exited before its event reached the server")
	}
}
