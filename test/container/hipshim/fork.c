// A forked child is a client of its own: whatever it does, the memory its
// parent holds stays accounted.
#include "fakehip.h"

#include <assert.h>
#include <stdlib.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

#define GIB ((size_t)1 << 30)

static size_t free_gib(void) {
  size_t bytes = 0;
  assert(hipMemGetInfo(&bytes, NULL) == hipSuccess);
  return bytes / GIB;
}

// Forks, runs the child to a normal exit() and requires it to succeed.
static void in_child(void (*body)(void *), void *arg) {
  pid_t pid = fork();
  assert(pid >= 0);
  if (!pid) {
    body(arg);
    exit(0);
  }
  int status;
  assert(waitpid(pid, &status, 0) == pid && status == 0);
}

static void idle(void *arg) { (void)arg; }

static void allocate(void *parents) {
  void *own;
  assert(free_gib() == 92);
  assert(hipMalloc(&own, 100 * GIB) == hipErrorOutOfMemory);
  assert(hipMalloc(&own, 10 * GIB) == hipSuccess && free_gib() == 82);
  assert(hipFree(parents) == hipErrorInvalidValue && free_gib() == 82);
}

int main(void) {
  void *held, *more;
  assert(hipMalloc(&held, 100 * GIB) == hipSuccess && free_gib() == 92);
  in_child(idle, NULL);
  assert(free_gib() == 92);
  in_child(allocate, held);
  assert(free_gib() == 92);
  assert(hipMalloc(&more, 150 * GIB) == hipErrorOutOfMemory);
  assert(hipFree(held) == hipSuccess && free_gib() == 192);

  // A child that outlives its parent keeps none of the parent's memory. The
  // grandchild stays alive until main closes the pipe, and drops the inherited
  // lock as soon as it is scheduled, so the release is awaited, not assumed.
  int alive[2];
  assert(pipe(alive) == 0);
  pid_t parent = fork();
  assert(parent >= 0);
  if (!parent) {
    assert(hipMalloc(&held, 100 * GIB) == hipSuccess);
    pid_t child = fork();
    assert(child >= 0);
    if (!child) {
      char byte;
      close(alive[1]);
      (void)!read(alive[0], &byte, 1);
      _exit(0);
    }
    _exit(0); // no exit handlers, as when killed
  }
  int status;
  assert(waitpid(parent, &status, 0) == parent && status == 0);
  close(alive[0]);
  struct timespec start, now, pause = {0, 10000000};
  assert(clock_gettime(CLOCK_MONOTONIC, &start) == 0);
  while (free_gib() != 192) {
    assert(clock_gettime(CLOCK_MONOTONIC, &now) == 0 && now.tv_sec - start.tv_sec < 30);
    nanosleep(&pause, NULL);
  }
  close(alive[1]); // the grandchild was alive for the whole check
  return 0;
}
