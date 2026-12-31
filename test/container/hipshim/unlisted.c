// A client that can take the shared lock but cannot create its usage file still
// counts what it holds itself.
#include "fakehip.h"

#include <assert.h>
#include <fcntl.h>
#include <sys/resource.h>
#include <unistd.h>

int main(void) {
  // Room for one more descriptor: the lock file gets it, the usage file does not.
  struct rlimit old, tight;
  assert(getrlimit(RLIMIT_NOFILE, &old) == 0);
  int next = open("/dev/null", O_RDONLY);
  assert(next >= 0 && close(next) == 0);
  tight = (struct rlimit){.rlim_cur = (rlim_t)next + 1, .rlim_max = old.rlim_max};
  assert(setrlimit(RLIMIT_NOFILE, &tight) == 0);
  assert(hipInit(0) == hipSuccess);
  assert(setrlimit(RLIMIT_NOFILE, &old) == 0);

  void *held, *more;
  assert(hipMalloc(&held, (size_t)150 << 30) == hipSuccess);
  assert(hipMalloc(&more, (size_t)150 << 30) == hipErrorOutOfMemory);
  assert(hipFree(held) == hipSuccess);
  return 0;
}
