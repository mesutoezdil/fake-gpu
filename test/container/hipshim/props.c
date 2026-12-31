// Device properties and peers against the fixture, run with
// HIP_VISIBLE_DEVICES=5,2,4: cards 5 and 4 are linked, 2 is linked to neither.
#include "fakehip.h"

#include <assert.h>
#include <string.h>

// The struct in AMD's hip_runtime_api.h, 6.4.1 and 7.1.0, on arm64 and amd64.
_Static_assert(sizeof(hipDeviceProp_t) == 1472, "size");
_Static_assert(offsetof(hipDeviceProp_t, pciBusID) == 584, "pciBusID");
_Static_assert(offsetof(hipDeviceProp_t, sharedMemPerBlockOptin) == 696, "sharedMemPerBlockOptin");
_Static_assert(offsetof(hipDeviceProp_t, gcnArchName) == 1160, "gcnArchName");
_Static_assert(offsetof(hipDeviceProp_t, asicRevision) == 1468, "asicRevision");

int main(void) {
  hipDeviceProp_t p;
  memset(&p, 0xff, sizeof(p));
  assert(hipGetDeviceProperties(&p, 1) == hipSuccess);
  assert(!strcmp(p.name, "AMD Instinct MI300X") && !strcmp(p.gcnArchName, "gfx942"));
  assert(p.totalGlobalMem == (size_t)192 << 30 && p.multiProcessorCount == 304);
  assert(p.major == 9 && p.minor == 4 && p.clockRate == 2100000 && p.memoryClockRate == 1300000);
  assert(p.pciDomainID == 0 && p.pciBusID == 3 && p.pciDeviceID == 0);
  assert(p.sharedMemPerBlock == 65536 && p.warpSize == 64 && p.arch.hasDoubles && !p.arch.hasSurfaceFuncs);
  assert(!memcmp(p.uuid.bytes, "9c4f000000000002", 16));
  assert(p.regsPerBlock == 0 && p.maxThreadsPerBlock == 0 && p.l2CacheSize == 0); // not known, so not made up
  assert(hipGetDeviceProperties(NULL, 0) == hipErrorInvalidValue);
  assert(hipGetDeviceProperties(&p, 3) == hipErrorInvalidDevice);
  assert(hipGetDeviceProperties(&p, -1) == hipErrorInvalidDevice);

  int peer = -1;
  assert(hipDeviceCanAccessPeer(&peer, 0, 2) == hipSuccess && peer == 1);
  assert(hipDeviceCanAccessPeer(&peer, 2, 0) == hipSuccess && peer == 1);
  assert(hipDeviceCanAccessPeer(&peer, 0, 1) == hipSuccess && peer == 0);
  assert(hipDeviceCanAccessPeer(&peer, 0, 0) == hipSuccess && peer == 0);
  assert(hipDeviceCanAccessPeer(&peer, 0, 3) == hipErrorInvalidDevice);
  assert(hipDeviceCanAccessPeer(NULL, 0, 1) == hipErrorInvalidValue);
  return 0;
}
