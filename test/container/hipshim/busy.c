// busy MIB: card 0 has MIB of VRAM free and grants all of it, but not more.
#include "fakehip.h"

#include <assert.h>
#include <stdio.h>
#include <stdlib.h>

int main(int argc, char **argv) {
  assert(argc == 2);
  size_t want = strtoull(argv[1], NULL, 10) << 20, got;
  void *p;
  if (!want) { // crashed
    assert(hipMalloc(&p, 4096) == hipErrorOutOfMemory && !p);
    return 0;
  }
  assert(hipMemGetInfo(&got, NULL) == hipSuccess);
  if (got != want) {
    fprintf(stderr, "busy: %zu MiB free, want %s\n", got >> 20, argv[1]);
    return 1;
  }
  assert(hipMalloc(&p, want + 1) == hipErrorOutOfMemory);
  assert(hipMalloc(&p, want) == hipSuccess && hipFree(p) == hipSuccess);
  return 0;
}
