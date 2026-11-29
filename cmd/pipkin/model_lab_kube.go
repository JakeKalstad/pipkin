package main

import (
	_ "embed"
	"os"
	"os/exec"
)

//go:embed model_lab_kube.py
var modelLabKubeScript string

func runModelLabKube(args []string) error {
	cmd := exec.Command("python3", append([]string{"-I", "-c", modelLabKubeScript}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
