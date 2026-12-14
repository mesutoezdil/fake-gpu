#include "fakehip.h"
#include <assert.h>
#include <sys/wait.h>
#include <unistd.h>

int main(void) {
  int ready[2], done[2];
  assert(pipe(ready) == 0 && pipe(done) == 0);
  pid_t child = fork();
  assert(child >= 0);
  if (!child) {
    void *p;
    assert(hipMalloc(&p, (size_t)24 << 20) == hipSuccess);
    assert(write(ready[1], "x", 1) == 1);
    char c;
    assert(read(done[0], &c, 1) == 1);
    assert(hipFree(p) == hipSuccess);
    return 0;
  }
  char c;
  assert(read(ready[0], &c, 1) == 1);
  void *p;
  assert(hipMalloc(&p, (size_t)24 << 20) == hipErrorOutOfMemory);
  size_t free_bytes;
  assert(hipMemGetInfo(&free_bytes, NULL) == hipSuccess && free_bytes == (size_t)8 << 20);
  assert(write(done[1], "x", 1) == 1);
  int status;
  assert(waitpid(child, &status, 0) == child && status == 0);
  assert(hipMalloc(&p, (size_t)24 << 20) == hipSuccess);
  assert(hipFree(p) == hipSuccess);
  return 0;
}
