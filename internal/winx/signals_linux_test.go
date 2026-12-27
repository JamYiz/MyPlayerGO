package winx

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A handler set without SA_ONSTACK gets it, and is otherwise the same.
func TestSignalsOnStack(t *testing.T) {
	var was, now kernelSigaction
	if !sigaction(unix.SIGCHLD, nil, &was) || was.handler <= 1 {
		t.Skip("no handler for SIGCHLD")
	}
	defer sigaction(unix.SIGCHLD, &was, nil)
	bare := was
	bare.flags &^= saOnStack
	if !sigaction(unix.SIGCHLD, &bare, nil) {
		t.Fatal("can't set")
	}
	signalsOnStack()
	want := bare
	want.flags |= saOnStack
	if !sigaction(unix.SIGCHLD, nil, &now) || now != want {
		t.Fatalf("%+v, want %+v", now, want)
	}
}
