package ovh

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A card joined to a running server is eth0 for an instant, and then takes its
// lasting name. The script must follow it.
func TestPrivateCardIsFollowedWhenItsNameChanges(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, mac := range map[string]string{"ens3": "fa:16:3e:00:00:03", "eth0": "fa:16:3e:00:00:07"} {
		write("net/"+name+"/address", mac+"\n", 0o644)
		write("net/"+name+"/device", "", 0o644)
	}
	write("netplan/.keep", "", 0o644)
	write("bin/ip", `#!/bin/sh
case "$*" in
*route*) echo "default via 192.0.2.1 dev ens3" ;;
*"dev ens3") echo "2: ens3 inet 192.0.2.7/32 scope global" ;;
*"dev ens7") [ -d `+dir+`/net/ens7 ] && echo "3: ens7 inet 10.1.0.124/24 scope global" ;;
esac
exit 0
`, 0o755)
	write("bin/netplan", "#!/bin/sh\n[ \"$1\" = apply ] && mv "+dir+"/net/eth0 "+dir+"/net/ens7\nexit 0\n", 0o755)
	for _, quiet := range []string{"sleep", "curl", "networkctl"} {
		write("bin/"+quiet, "#!/bin/sh\nexit 0\n", 0o755)
	}
	script := strings.NewReplacer("/sys/class/net", dir+"/net", "/etc/netplan", dir+"/netplan").Replace(privateNIC)

	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OVH private NIC ens7: 10.1.0.124/24") {
		t.Fatalf("%v\n%s", err, out)
	}
	plan, _ := os.ReadFile(filepath.Join(dir, "netplan/60-flui-private.yaml"))
	if !strings.Contains(string(plan), `macaddress: "fa:16:3e:00:00:07"`) || strings.Contains(string(plan), "eth0") {
		t.Fatalf("the card is not named by its hardware address:\n%s", plan)
	}
	if !strings.Contains(string(plan), `      set-name: "ens7"`) {
		t.Fatalf("the card would take another name once the server has been off:\n%s", plan)
	}
	if !strings.Contains(string(plan), "type: unreachable") {
		t.Fatalf("the server would still prefer IPv6, which Google's registries refuse:\n%s", plan)
	}
}
