package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

var updateContract = flag.Bool("update-contract", false, "rewrite testdata/skills-contract.json from ak skills contract -json")

// The golden file pins the published contract. A change to it is a change
// to what packs may rely on: within a contract the kernel only adds, and a
// rename or removal bumps skills.ContractVersion (docs/pack-contract.md).
// Rewrite it with go test ./cmd/ak -run Contract -update-contract.
func TestSkillsContractGolden(t *testing.T) {
	// It reads no store, and works in a worker run.
	out, errOut, code := ak(t, []string{"AK_HOME=" + filepath.Join(t.TempDir(), "none"), "AK_TOKEN=tok"}, "",
		"skills", "contract", "-json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	golden := filepath.Join("testdata", "skills-contract.json")
	if *updateContract {
		if err := os.WriteFile(golden, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want) {
		t.Fatalf("ak skills contract -json changed; if that is meant, rerun with -update-contract and check the diff.\ngot:\n%s", out)
	}
	var c packContract
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		t.Fatal(err)
	}
	if c.Contract != skills.ContractVersion || !bytes.Equal(compact(t, c.Graph.Schema), compact(t, skills.GraphSchema)) ||
		!bytes.Equal(compact(t, c.Verdict.JSONSchema), compact(t, worker.PRVerdictJSONSchema)) {
		t.Fatal("the contract doesn't carry the kernel's version and schemas")
	}
}

func compact(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Every command the contract keeps stable for pack tooling, and each of its
// flags, is one ak still has.
func TestSkillsContractCLI(t *testing.T) {
	for _, line := range contractCLI {
		words := strings.Fields(strings.TrimPrefix(line, "ak "))
		var cmd []string
		for _, w := range words {
			if strings.HasPrefix(w, "-") || strings.HasPrefix(w, "[") || strings.ToUpper(w) == w {
				break
			}
			cmd = append(cmd, w)
		}
		_, errOut, _ := ak(t, []string{"AK_HOME=" + t.TempDir()}, "", append(cmd, "-h")...)
		for _, w := range words {
			f := strings.Trim(w, "[]")
			if !strings.HasPrefix(f, "-") {
				continue
			}
			if !strings.Contains(errOut, "  "+f+" ") && !strings.Contains(errOut, "  "+f+"\n") {
				t.Errorf("%s: ak %s -h doesn't list %s:\n%s", line, strings.Join(cmd, " "), f, errOut)
			}
		}
	}
}
