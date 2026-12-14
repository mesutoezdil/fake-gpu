#include "fakehip.h"

#include <assert.h>
#include <stdio.h>
#include <stdlib.h>

int main(int argc, char **argv) {
  assert(argc == 2 || argc == 3);
  int want = atoi(argv[1]), count = -1;
  assert(hipGetDeviceCount(&count) == hipSuccess);
  if (count != want) {
    fprintf(stderr, "visibility %s: got %d devices, want %d\n",
            getenv("HIP_VISIBLE_DEVICES") ? getenv("HIP_VISIBLE_DEVICES") : "unset", count, want);
    return 1;
  }
  if (!count) {
    assert(hipInit(0) == hipErrorNoDevice);
    return 0;
  }
  if (argc == 3) {
    size_t total = 0;
    assert(hipDeviceTotalMem(&total, count - 1) == hipSuccess);
    assert(total == (size_t)strtoull(argv[2], NULL, 10) << 20);
  }
  puts("fakehip: visibility PASS");
  return 0;
}
