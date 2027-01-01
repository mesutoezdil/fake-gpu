// Copies, fills and frees are checked against what HIP allocated.
#define _GNU_SOURCE
#include "fakehip.h"

#include <assert.h>
#include <errno.h>
#include <string.h>
#include <sys/syscall.h>
#include <unistd.h>

static void *fail_unmap;

int munmap(void *addr, size_t size) {
  if (fail_unmap && addr == fail_unmap) {
    errno = EINVAL;
    return -1;
  }
  return syscall(SYS_munmap, addr, size);
}

int main(void) {
  char buf[8192] = "", other[16] = "x";
  char *dev, *host;
  void *none;
  size_t before, after;
  assert(hipMemGetInfo(&before, NULL) == hipSuccess);
  assert(hipMalloc((void **)&dev, 4096) == hipSuccess);
  assert(hipHostMalloc((void **)&host, 4096, hipHostMallocDefault) == hipSuccess);
  assert(hipMemGetInfo(&after, NULL) == hipSuccess && before - after == 4096);

  // Up to the last byte, but not one more, from the start or from inside.
  assert(hipMemcpy(dev, buf, 4096, hipMemcpyHostToDevice) == hipSuccess);
  assert(hipMemcpy(dev, buf, 4097, hipMemcpyHostToDevice) == hipErrorInvalidValue);
  assert(hipMemcpy(buf, dev, 4097, hipMemcpyDeviceToHost) == hipErrorInvalidValue);
  assert(hipMemcpy(dev + 4000, buf, 96, hipMemcpyHostToDevice) == hipSuccess);
  assert(hipMemcpy(dev + 4000, buf, 97, hipMemcpyHostToDevice) == hipErrorInvalidValue);
  assert(hipMemcpy(host, dev, 4097, hipMemcpyDefault) == hipErrorInvalidValue);
  void *tiny;
  assert(hipMalloc(&tiny, 1) == hipSuccess);
  assert(hipMemcpy((char *)tiny + 1, buf, 1, hipMemcpyDefault) == hipErrorInvalidValue);
  assert(hipMemcpy(buf, (char *)tiny + 1, 1, hipMemcpyDefault) == hipErrorInvalidValue);
  assert(hipFree(tiny) == hipSuccess);
  assert(hipMemset(dev, 1, 4096) == hipSuccess && dev[4095] == 1);
  assert(hipMemset(dev, 0, 1 << 20) == hipErrorInvalidValue);
  assert(hipMemset(dev + 4095, 2, 1) == hipSuccess && dev[4095] == 2);
  assert(hipMemset(dev + 4095, 2, 2) == hipErrorInvalidValue);
  assert(hipMemset(host, 3, 4096) == hipSuccess && host[4095] == 3);

  // Wider fills count elements, not bytes.
  assert(hipMemsetD8(dev, 0xab, 4096) == hipSuccess && dev[4095] == (char)0xab);
  assert(hipMemsetD16(dev, 0x1234, 2048) == hipSuccess && ((unsigned short *)dev)[2047] == 0x1234);
  assert(hipMemsetD16(dev, 0, 2049) == hipErrorInvalidValue);
  assert(hipMemsetD32(dev, 0x12345678, 1024) == hipSuccess && ((int *)dev)[1023] == 0x12345678);
  assert(hipMemsetD32(dev + 4, 0, 1024) == hipErrorInvalidValue);
  assert(hipMemsetD32(dev, 0, (size_t)1 << 62) == hipErrorInvalidValue); // would wrap to 0 bytes
  assert(hipMemsetD32(NULL, 0, 0) == hipSuccess && hipMemsetD32(NULL, 0, 1) == hipErrorInvalidValue);

  void *seen;
  assert(hipHostGetDevicePointer(&seen, host + 8, 0) == hipSuccess && seen == host + 8);
  assert(hipHostGetDevicePointer(&seen, host, 1) == hipErrorInvalidValue);
  assert(hipHostGetDevicePointer(&seen, buf, 0) == hipErrorInvalidValue);

  // HIP fills only its own memory, and copies between two plain host pointers
  // only when the kind says so.
  assert(hipMemset(buf, 1, 16) == hipErrorInvalidValue && buf[0] == 0);
  assert(hipMemcpy(buf, other, 16, hipMemcpyHostToDevice) == hipErrorInvalidValue && buf[0] == 0);
  assert(hipMemcpy(buf, other, 16, hipMemcpyHostToHost) == hipSuccess && buf[0] == 'x');

  // Either free takes either kind, once.
  assert(hipHostFree(buf) == hipErrorInvalidValue);
  fail_unmap = dev;
  assert(hipHostFree(dev) == hipErrorUnknown);
  assert(hipMemGetInfo(&after, NULL) == hipSuccess && before - after == 4096);
  fail_unmap = NULL;
  assert(hipHostFree(dev) == hipSuccess && hipHostFree(dev) == hipErrorInvalidValue);
  assert(hipFree(host) == hipSuccess && hipHostFree(host) == hipErrorInvalidValue);
  assert(hipHostFree(NULL) == hipSuccess);
  assert(hipMemGetInfo(&after, NULL) == hipSuccess && after == before);

  assert(hipHostMalloc(&none, 16, hipHostMallocCoherent | hipHostMallocNonCoherent) == hipErrorInvalidValue);
  assert(none == NULL);
  assert(hipHostMalloc(&none, 0, 0) == hipSuccess && none == NULL);
  return 0;
}
