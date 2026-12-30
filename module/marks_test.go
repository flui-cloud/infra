package module

import (
	"maps"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
)

const (
	narrow  = 255
	anID    = "3f0c9a52-7b1e-4c55-9d20-6a1f0e8b7c34"
	otherID = "00000000-0000-4000-8000-0000000000ff"
	digest  = "5bde67d587e9c0b0f01a6d84a91949ba70f34091"
)

// The labels Flui really sends, with the longest name a cluster can have whose
// servers still have a valid host name.
func fluis(cluster string) map[string]contract.Labels {
	own := func(key, role string, more contract.Labels) contract.Labels {
		out := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui, contract.LabelInstallation: anID, contract.LabelKey: key, contract.LabelRole: role}
		maps.Copy(out, more)
		return out
	}
	firewall, network := "flui-"+cluster+"-c1hrux", cluster+"-network"
	return map[string]contract.Labels{
		firewall: own("firewall-"+digest, "main", contract.Labels{
			"flui-resource-type": "cluster-firewall", "flui-cluster-id": otherID, "flui-firewall-id": anID}),
		network: own("network-"+digest, "main", contract.Labels{
			"flui-resource-type": "vnet", "flui-vnet-name": network, "flui-cluster-id": otherID}),
		cluster + "-flui-shared": own("server-"+digest, "volume-1", contract.Labels{
			"flui-resource-type": "cluster-node", "flui-cluster-id": otherID, "flui-cluster-name": cluster, "flui-node-id": anID, "flui-node-type": "master", "flui-environment": "production"}),
	}
}

func TestFluisLabelsFitANarrowLine(t *testing.T) {
	for _, cluster := range []string{"edge-ams", strings.Repeat("long-name", 6) + "-x"} {
		for name, labels := range fluis(cluster) {
			line, err := Marked(name, labels, narrow)
			if err != nil {
				t.Errorf("%v", err)
				continue
			}
			if back, read := Unmarked(line); back != name || !maps.Equal(read, labels) {
				t.Errorf("%q read as %q %v", line, back, read)
			}
		}
	}
}

func TestALineThatFitsKeepsItsLabelsWhenRenamed(t *testing.T) {
	for name, labels := range fluis("edge") {
		line, err := Marked(name, labels, narrow)
		if err != nil {
			t.Fatal(err)
		}
		if _, read := Unmarked(strings.Replace(line, name, "x", 1)); !maps.Equal(read, labels) {
			t.Errorf("%q read as %v", line, read)
		}
	}
}

func TestALineThatRepeatsItsNameIsStillFluisWhenRenamed(t *testing.T) {
	labels := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui, "flui-cluster-id": anID, "flui-cluster-name": "my-long-name"}
	made := strings.Replace(line("my-long-name-disk", labels, true), "my-long-name-disk", "x", 1)
	delete(labels, "flui-cluster-name")
	if name, read := Unmarked(made); name != "x" || !maps.Equal(read, labels) {
		t.Errorf("%q read as %q %v", made, name, read)
	}
}

func TestSignsInAValueAreNotReadAsPacked(t *testing.T) {
	labels := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui, "a": "@3.x", "b": "!abc/@/!", "c d": "my-name/é ]%", "e": "", "f": strings.ToUpper(anID), "cn": "my-name", "long": "my-name-and-é", "g": "é " + digest, "h": "my-name-" + anID, "i": digest + "-x"}
	for _, tight := range []bool{false, true} {
		made := line("my-name", labels, tight)
		if name, read := Unmarked(made); name != "my-name" || !maps.Equal(read, labels) {
			t.Fatalf("%q read as %q %v", made, name, read)
		}
	}
}

func TestLinesThatAreNotFluis(t *testing.T) {
	for _, by := range []string{"by hand", "x [flui i=%zz]", "x [flui c=!short]"} {
		if name, l := Unmarked(by); name != by || len(l) != 0 {
			t.Errorf("%q read as %q %v", by, name, l)
		}
	}
	if _, l := Unmarked("x [flui i=" + anID + " flui-cluster-id=" + otherID + "]"); l["flui-cluster-id"] != otherID || l[contract.LabelInstallation] != anID {
		t.Errorf("an older line read as %v", l)
	}
	if _, err := Marked(strings.Repeat("x", narrow), nil, narrow); err == nil {
		t.Error("a line that cannot fit was accepted")
	}
}
