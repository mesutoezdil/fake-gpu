// The clients of one card may run as different users. With fs.protected_regular
// set, Linux refuses O_CREAT on a file another user owns in a sticky directory.
// This open() refuses it for any existing file, since the sysctl is not ours to
// change here; the VRAM limit must still be shared.
#define _GNU_SOURCE
#include "fakehip.h"

#include <assert.h>
#include <errno.h>
#include <fcntl.h>
#include <stdarg.h>
#include <sys/wait.h>
#include <unistd.h>

int open(const char *path, int flags, ...) {
  mode_t mode = 0;
  if (flags & O_CREAT) {
    va_list args;
    va_start(args, flags);
    mode = (mode_t)va_arg(args, int);
    va_end(args);
    if (!(flags & O_EXCL) && access(path, F_OK) == 0) {
      errno = EACCES;
      return -1;
    }
  }
  return openat(AT_FDCWD, path, flags, mode);
}

int main(void) {
  void *p;
  assert(hipMalloc(&p, (size_t)150 << 30) == hipSuccess); // creates the lock file
  pid_t child = fork();
  assert(child >= 0);
  if (!child) // opens it a second time
    _exit(hipMalloc(&p, (size_t)150 << 30) == hipErrorOutOfMemory ? 0 : 1);
  int status;
  assert(waitpid(child, &status, 0) == child && status == 0);
  assert(hipFree(p) == hipSuccess);
  return 0;
}
