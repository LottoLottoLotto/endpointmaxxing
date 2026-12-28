//go:build !unix

package ttbundle

import (
	"os"
	"os/exec"
)

func execReplace(plan *ExecPlan) error {
	cmd := exec.Command(plan.Binary, plan.Argv[1:]...)
	cmd.Dir = plan.Cwd
	cmd.Env = plan.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
