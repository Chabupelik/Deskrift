package main

import (
	"testing"
)

func TestAcquireSingleInstanceMutex(t *testing.T) {
	release1, already1 := acquireSingleInstanceMutex()
	if already1 {
		t.Fatalf("expected first mutex acquisition to succeed")
	}
	defer release1()

	release2, already2 := acquireSingleInstanceMutex()
	if !already2 {
		if release2 != nil {
			release2()
		}
		t.Fatalf("expected second mutex acquisition to report already running")
	}
}
