package main

import (
	"os"
	"strings"
	"testing"
)

// Azure's plain HTTP port has the same handler as the other, so an instance that a
// firewall keeps out would come in there. Which ports have doors is decided in
// start, which no test runs in this process.
func TestBothOfAzuresPortsHaveDoors(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "range []int{*azPort, *azHTTPPort} {") || strings.Count(string(b), "doors.Behind(") != 1 {
		t.Error("one of Azure's ports has no doors")
	}
}
