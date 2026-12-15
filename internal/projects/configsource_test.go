package projects_test

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestTheSourceReadsTheHeadOfMainAndTheFilesOfFactoryAtItWithoutTheSchemaDirectory(t *testing.T) {
	rig := newPolicyRig(t)
	want := policyTreeFiles(policyDocYAML)
	all := maps.Clone(want)
	all["schema/policy.schema.json"] = []byte("{}\n")
	rig.push(all)
	rig.forge.Commit(policyInfraRepo, "main", "elsewhere", map[string]string{"k8s/other.yaml": "kind: Service\n"})
	head := rig.forge.Branch(policyInfraRepo, "main")
	ctx := context.Background()

	got, err := rig.src.Head(ctx)
	if err != nil || got != head {
		t.Fatalf("Head = %q, %v, want %s", got, err, head)
	}
	files, err := rig.src.Files(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.EqualFunc(files, want, bytes.Equal) {
		t.Fatalf("Files = %v, want %v", slices.Sorted(maps.Keys(files)), slices.Sorted(maps.Keys(want)))
	}
	reqs := rig.forge.Requests()
	if len(reqs) == 0 {
		t.Fatal("the source made no request")
	}
	for _, q := range reqs {
		if q.Auth != "token cfg-tok" {
			t.Errorf("%s %s sent %q, want the config token", q.Method, q.Path, q.Auth)
		}
	}
}

func TestTheSourceRefusesASymbolicLinkInTheDirectory(t *testing.T) {
	rig := newPolicyRig(t)
	rig.push(policyTreeFiles(policyDocYAML))
	head := rig.forge.CommitSymlink(policyInfraRepo, "main", "link", "factory/processes/linked.yaml", "maintenance.yaml")
	if _, err := rig.src.Files(context.Background(), head); err == nil || !strings.Contains(err.Error(), "processes/linked.yaml: the tree holds regular files only") {
		t.Fatalf("Files with a symbolic link = %v", err)
	}
}
