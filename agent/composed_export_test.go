package agent

import "os/exec"

// The composed launch test lives in package agent_test, because it drives the
// manager through cli, which imports this package. These hand it TestMain's
// stub directory and private tmux server.

func StubBinDirForTest() string { return stubBinDir }

func TmuxCommandForTest(args ...string) *exec.Cmd { return testTmuxCommand(args...) }
