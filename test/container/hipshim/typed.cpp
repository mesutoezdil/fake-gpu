// C++ callers pass typed pointers and leave the host flags out.
#include "fakehip.h"

#include <cassert>

int main() {
  float *device = nullptr, *host = nullptr;
  void *plain = nullptr;
  assert(hipMalloc(&device, 4 * sizeof(float)) == hipSuccess && device);
  assert(hipHostMalloc(&host, 4 * sizeof(float)) == hipSuccess && host);
  assert(hipHostMalloc(&plain, 16) == hipSuccess && plain);
  hipDeviceptr_t address = device;
  assert(hipMemcpy(address, host, 16, hipMemcpyHostToDevice) == hipSuccess);
  assert(hipFree(device) == hipSuccess && hipHostFree(host) == hipSuccess && hipHostFree(plain) == hipSuccess);
  return 0;
}
