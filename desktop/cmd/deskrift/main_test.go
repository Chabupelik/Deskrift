package main

import (
	"fmt"
	"os"
	"testing"
)

func TestAcquireSingleInstanceMutex(t *testing.T) {
	name := fmt.Sprintf(`Local\DeskriftAgentMutexTest_%d`, os.Getpid())
	release1, already1 := acquireNamedMutex(name)
	if already1 {
		t.Fatalf("expected first mutex acquisition to succeed")
	}
	defer release1()

	release2, already2 := acquireNamedMutex(name)
	if !already2 {
		if release2 != nil {
			release2()
		}
		t.Fatalf("expected second mutex acquisition to report already running")
	}
}
