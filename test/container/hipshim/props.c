// Device properties and peers against the fixture, run with
// HIP_VISIBLE_DEVICES=5,2,4: cards 5 and 4 are linked, 2 is linked to neither.
#include "fakehip.h"

#include <assert.h>
#include <stdint.h>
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
  assert(p.regsPerBlock == 65536 && p.regsPerMultiprocessor == 65536 && p.maxThreadsPerMultiProcessor == 2048);
  assert(p.l2CacheSize == 4 << 20 && p.persistingL2CacheMaxSize == 4 << 20 && p.memoryBusWidth == 8192);
  assert(p.totalConstMem == INT32_MAX && p.memPitch == INT32_MAX); // three quarters of 192 GiB, capped as HIP does
  assert(p.unifiedAddressing == 1 && p.managedMemory == 1 && p.streamPrioritiesSupported == 1);
  assert(p.cooperativeLaunch == 1 && p.memoryPoolsSupported == 1);
  assert(p.maxThreadsPerBlock == 1024 && p.maxThreadsDim[0] == 1024);
  assert(hipGetDeviceProperties(NULL, 0) == hipErrorInvalidValue);
  assert(hipGetDeviceProperties(&p, 3) == hipErrorInvalidDevice);
  assert(hipGetDeviceProperties(&p, -1) == hipErrorInvalidDevice);

  // hipDeviceGetAttribute agrees with the struct, with the numbers of hip_runtime_api.h.
  int v = -1;
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)87, 1) == hipSuccess && v == 64);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)63, 1) == hipSuccess && v == 304);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)5, 1) == hipSuccess && v == 2100000);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)60, 1) == hipSuccess && v == 1300000);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)23, 1) == hipSuccess && v == 9);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)61, 1) == hipSuccess && v == 4);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)56, 1) == hipSuccess && v == 1024);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)74, 1) == hipSuccess && v == 65536);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)67, 1) == hipSuccess && v == 3);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)68, 1) == hipSuccess && v == 0);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)69, 1) == hipSuccess && v == 0);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)8, 1) == hipSuccess && v == 1);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)16, 1) == hipSuccess && v == 0);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)19, 1) == hipSuccess && v == 4 << 20);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)24, 1) == hipSuccess && v == 1);
  v = -1;
  assert(hipDeviceGetAttribute(&v, hipDeviceAttributeMemoryBusWidth, 1) == hipSuccess && v == 8192);
  assert(hipDeviceGetAttribute(&v, hipDeviceAttributeStreamPrioritiesSupported, 1) == hipSuccess && v == 1);
  assert(hipDeviceGetAttribute(&v, hipDeviceAttributeMaxThreadsPerMultiProcessor, 1) == hipSuccess && v == 2048);
  v = -1;
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)99999, 1) == hipErrorInvalidValue && v == -1);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)64, 1) == hipErrorInvalidValue); // unused slot
  assert(hipDeviceGetAttribute(NULL, (hipDeviceAttribute_t)87, 1) == hipErrorInvalidValue);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)87, 3) == hipErrorInvalidDevice);
  assert(hipDeviceGetAttribute(&v, (hipDeviceAttribute_t)87, -1) == hipErrorInvalidDevice);

  int peer = -1;
  assert(hipDeviceCanAccessPeer(&peer, 0, 2) == hipSuccess && peer == 1);
  assert(hipDeviceCanAccessPeer(&peer, 2, 0) == hipSuccess && peer == 1);
  assert(hipDeviceCanAccessPeer(&peer, 0, 1) == hipSuccess && peer == 0);
  assert(hipDeviceCanAccessPeer(&peer, 0, 0) == hipSuccess && peer == 0);
  assert(hipDeviceCanAccessPeer(&peer, 0, 3) == hipErrorInvalidDevice);
  assert(hipDeviceCanAccessPeer(NULL, 0, 1) == hipErrorInvalidValue);
  return 0;
}
