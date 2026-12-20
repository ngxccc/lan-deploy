package agent

import (
	"strings"
	"testing"

	"lan-deploy/internal/deploy"
)

func TestStripTeraByteSourcePartArg(t *testing.T) {
	spec := deploy.CommandSpec{
		Name: "/tmp/lan-deploy/bin/imagel",
		Args: []string{"-r", "--con", "--uy", "-o", "--rb:0", "--f:/tmp/win.tbi", "--d:/dev/sda@0x3", "--sp:0x1", "-x", "--cd"},
	}
	got, changed := stripTeraByteSourcePartArg(spec)
	if !changed {
		t.Fatal("expected --sp:0x1 to be removed")
	}
	if strings.Contains(strings.Join(got.Args, " "), "--sp:") {
		t.Fatalf("expected --sp: removed, got %v", got.Args)
	}
	if _, changedAgain := stripTeraByteSourcePartArg(got); changedAgain {
		t.Fatal("expected changed=false when no --sp: flag exists")
	}
	other := deploy.CommandSpec{Name: "wimlib-imagex", Args: []string{"apply", "a.wim", "--sp:1"}}
	if _, changedOther := stripTeraByteSourcePartArg(other); changedOther {
		t.Fatal("must not touch non-imagel commands")
	}
}
