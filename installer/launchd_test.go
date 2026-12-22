package installer

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the installer's actual switch and EXIT trap with file-backed fake
// launchd jobs. No system service or real home directory is touched.
func TestLaunchdRollback(t *testing.T) {
	_, body, ok := strings.Cut(string(InstallDarwin), "# launchd may still")
	if !ok {
		t.Fatal("missing activation script")
	}
	_, body, _ = strings.Cut(body, "\n")
	for _, scenario := range []string{"transient", "controller", "bootstrap"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command("sh", "-eu", "-c", `
root=$PWD
release=$root/new
previous=$root/old
agents=$root/agents
target=mock
ca=$root/ca
address=127.0.0.1
port=443
domain=one.test
authority=$domain
bind=$address
internal=19443
mkdir new old agents jobs
touch "$ca" "$release/pool.hold"
ln -s "$previous" current
for agent in caddy controller gateway https; do
    touch "new/$agent.plist" "old/$agent.plist" "jobs/$agent"
done
printf '%s\n' '#!/bin/sh' 'if [ "$1" = version ]; then echo pool-v1; exit; fi' 'if [ "$SCENARIO" = bootstrap ]; then exit 7; fi' 'echo ok' > new/one
chmod 700 new/one
cp new/one old/one
sleep(){ :; }
unlock(){ :; }
curl(){ :; }
netstat(){ echo "tcp4 0 0 $address.$port xx LISTEN"; }
launchctl(){
    case "$1" in
    print) test -f "jobs/$(basename "$2")" ;;
    bootout) unlink "jobs/$(basename "$2")" ;;
    bootstrap)
        label=$(basename "$3" .plist)
        echo "$(basename "$(readlink current)") $label" >> attempts
        if [ "$label" = controller ]; then
            if [ "$SCENARIO" = controller ]; then return 5; fi
            if [ "$SCENARIO" = transient ] && [ ! -e retried ]; then touch retried; return 5; fi
        fi
        touch "jobs/$label" ;;
    *) return 1 ;;
    esac
}
`+body)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "SCENARIO="+scenario)
			out, err := cmd.CombinedOutput()
			link, _ := os.Readlink(filepath.Join(dir, "current"))
			events, _ := os.ReadFile(filepath.Join(dir, "attempts"))
			if scenario == "transient" {
				if err != nil || filepath.Base(link) != "new" || strings.Count(string(events), "new controller") != 2 || strings.TrimSpace(string(out)) != "ok" {
					t.Fatal(err, string(out), link, string(events))
				}
				return
			}
			if err == nil || filepath.Base(link) != "old" || !strings.Contains(string(events), "old gateway") || !strings.Contains(string(events), "old https") {
				t.Fatal(err, string(out), link, string(events))
			}
			if scenario == "bootstrap" && cmd.ProcessState.ExitCode() != 7 {
				t.Fatal("lost original bootstrap error", string(out))
			}
		})
	}
}
