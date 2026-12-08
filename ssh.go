package main

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const prepareCommand = `printf 'METALFLEET:preflight\n'; if [ "$(id -u)" -eq 0 ]; then exec /bin/sh -s; else exec sudo -n /bin/sh -s; fi`

type sshInstaller struct {
	binary string
	script string
}

func newSSHInstaller(binary string) sshInstaller {
	script, err := files.ReadFile("installer/prepare.sh")
	if err != nil {
		panic(err)
	}
	return sshInstaller{binary: binary, script: string(script)}
}

func (installer sshInstaller) enroll(ctx context.Context, target string, report func(string, string)) error {
	cmd := sshProcess(ctx, installer.binary, target, prepareCommand, installer.script)
	output, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("read SSH output: %w", err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start OpenSSH: %w", err)
	}

	var lastStage, detail string
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if stage, marked := strings.CutPrefix(line, "METALFLEET:"); marked {
			lastStage = stage
			detail = ""
			report(stage, "")
			continue
		}
		if line != "" {
			detail = line
			if len(detail) > 1024 {
				detail = detail[:1024]
			}
			report("", detail)
		}
	}
	scanErr := scanner.Err()
	_ = output.Close()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return fmt.Errorf("enrollment interrupted: %w", ctx.Err())
	}
	if scanErr != nil {
		return fmt.Errorf("read SSH output: %w", scanErr)
	}
	if waitErr != nil {
		if detail != "" {
			return fmt.Errorf("SSH exited with an error: %s", detail)
		}
		return fmt.Errorf("SSH exited with an error: %w", waitErr)
	}
	if lastStage != "ready" {
		return fmt.Errorf("remote command exited before Incus readiness was verified")
	}
	return nil
}

func sshProcess(ctx context.Context, binary, target, command, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary,
		"-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", "--", target, command)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = strings.NewReader(script)
	return cmd
}
