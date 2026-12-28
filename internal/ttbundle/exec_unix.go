//go:build unix

package ttbundle

import (
	"os"
	"syscall"
)

func execReplace(plan *ExecPlan) error {
	if plan.Cwd != "" {
		if err := os.Chdir(plan.Cwd); err != nil {
			return err
		}
	}
	return syscall.Exec(plan.Binary, plan.Argv, plan.Env)
}
