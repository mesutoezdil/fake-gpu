#include "fakehip.h"

#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

int main(int argc, char **argv) {
  if (argc == 2 && !strcmp(argv[1], "retry")) {
    char *root = strdup(getenv("FAKE_GPU_STATE_DIR"));
    assert(root && setenv("FAKE_GPU_STATE_DIR", "/nowhere", 1) == 0);
    int count = -1;
    assert(hipGetDeviceCount(&count) == hipErrorNoDevice && count == 0);
    assert(setenv("FAKE_GPU_STATE_DIR", root, 1) == 0);
    assert(hipGetDeviceCount(&count) == hipSuccess && count == 8);
    free(root);
    return 0;
  }
  assert(argc == 2 || argc == 3);
  int want = atoi(argv[1]), count = -1;
  hipError_t status = hipGetDeviceCount(&count);
  if (count != want) {
    const char *rocr = getenv("ROCR_VISIBLE_DEVICES"), *hip = getenv("HIP_VISIBLE_DEVICES");
    fprintf(stderr, "ROCR_VISIBLE_DEVICES=%s HIP_VISIBLE_DEVICES=%s: got %d devices, want %d\n",
            rocr ? rocr : "(unset)", hip ? hip : "(unset)", count, want);
    return 1;
  }
  assert(status == (want ? hipSuccess : hipErrorNoDevice));
  if (!count) {
    assert(hipInit(0) == hipErrorNoDevice && hipGetDevice(NULL) == hipErrorNoDevice);
    assert(hipFree(NULL) == hipErrorNoDevice && hipMemset(NULL, 0, 0) == hipErrorNoDevice);
    return 0;
  }
  // The third argument is the VRAM of the last device in MiB, which tells one
  // card of the fixture from the others.
  if (argc == 3) {
    size_t total = 0;
    assert(hipDeviceTotalMem(&total, count - 1) == hipSuccess);
    assert(total == (size_t)strtoull(argv[2], NULL, 10) << 20);
  }
  puts("fakehip: visibility PASS");
  return 0;
}
