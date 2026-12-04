package daemon_test

import (
	"flag"
	"runtime"
	"strconv"
	"testing"
)

// maxParallel is how many of this package's tests run at once, unless
// -parallel says otherwise or GOMAXPROCS is lower. Each test starts git, sh
// and a fake claude as child processes, and in the VM issuedog runs in, the
// kernel's cost of starting a process grows with how many start at once:
// past about 4, the package gets slower, not faster. At GOMAXPROCS's 14
// there, it took 18 minutes, past go test's 10 minute timeout, and at 4,
// under 5.
const maxParallel = 4

func TestMain(m *testing.M) {
	flag.Parse()
	set := false
	flag.Visit(func(f *flag.Flag) { set = set || f.Name == "test.parallel" })
	if !set && runtime.GOMAXPROCS(0) > maxParallel {
		if err := flag.Set("test.parallel", strconv.Itoa(maxParallel)); err != nil {
			panic(err)
		}
	}
	m.Run()
}
