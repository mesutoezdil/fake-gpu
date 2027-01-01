// A snapshot with a very long GPU name and no KFD topology: the rows after the
// name must still parse, and the wave and LDS sizes fall back to CDNA values.
#include "fakehip.h"

#include <assert.h>
#include <string.h>

int main(void) {
  hipDeviceProp_t p;
  memset(&p, 0xff, sizeof(p));
  assert(hipGetDeviceProperties(&p, 0) == hipSuccess);
  assert(strlen(p.name) == 127);
  assert(p.multiProcessorCount == 304 && p.pciBusID == 3 && p.clockRate == 2100000);
  assert(p.warpSize == 64 && p.sharedMemPerBlock == 65536);
  assert(p.memoryBusWidth == 0 && p.l2CacheSize == 0); // the snapshot states neither
  int v = -1;
  assert(hipDeviceGetAttribute(&v, hipDeviceAttributeWarpSize, 0) == hipSuccess && v == 64);
  assert(hipDeviceGetAttribute(&v, hipDeviceAttributeMaxSharedMemoryPerBlock, 0) == hipSuccess && v == 65536);
  return 0;
}
