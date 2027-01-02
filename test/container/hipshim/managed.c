// Managed and the other allocation calls: managed memory spills past VRAM and
// counts against no card, the rest draw on the card like hipMalloc.
#include "fakehip.h"

#include <assert.h>
#include <string.h>

#define GIB ((size_t)1 << 30)

static size_t free_gib(void) {
  size_t bytes = 0;
  assert(hipMemGetInfo(&bytes, NULL) == hipSuccess);
  return bytes / GIB;
}

int main(void) {
  void *spill = NULL, *more = NULL, *none = (void *)1;
  assert(free_gib() == 192);
  assert(hipMallocManaged(&spill, 300 * GIB, hipMemAttachGlobal) == hipSuccess && spill);
  assert(free_gib() == 192);
  assert(hipMalloc(&more, 193 * GIB) == hipErrorOutOfMemory);
  memset(spill, 0x5a, 4096);
  assert(((char *)spill)[100] == 0x5a);
  assert(hipMemset((char *)spill + GIB, 1, 16) == hipSuccess);
  assert(hipMallocManaged(&more, GIB, 0) == hipErrorInvalidValue);
  assert(hipMallocManaged(NULL, GIB, hipMemAttachGlobal) == hipErrorInvalidValue);
  assert(hipMallocManaged(&none, 0, hipMemAttachHost) == hipSuccess && none == NULL);
  assert(hipFree(spill) == hipSuccess && hipFree(spill) == hipErrorInvalidValue);

  size_t pitch = 0;
  void *image = NULL;
  assert(hipMallocPitch(&image, &pitch, 1000, 64) == hipSuccess && pitch == 1024);
  assert(hipMemGetInfo(&pitch, NULL) == hipSuccess && pitch == 192 * GIB - 1024 * 64);
  assert(hipFree(image) == hipSuccess);
  assert(hipMallocPitch(&image, &pitch, 1, (size_t)-1) == hipErrorOutOfMemory);
  assert(hipMallocPitch(&image, NULL, 1, 1) == hipErrorInvalidValue);

  void *queued = NULL;
  assert(hipMallocAsync(&queued, 100 * GIB, NULL) == hipSuccess && free_gib() == 92);
  assert(hipFreeAsync(queued, NULL) == hipSuccess && free_gib() == 192);
  assert(hipMallocAsync(&queued, 193 * GIB, NULL) == hipErrorOutOfMemory);
  hipMemPool_t pool = (hipMemPool_t)&queued;
  assert(hipMallocFromPoolAsync(&queued, 8 * GIB, pool, NULL) == hipSuccess && free_gib() == 184);
  assert(hipFree(queued) == hipSuccess && free_gib() == 192);
  assert(hipMallocFromPoolAsync(&queued, GIB, NULL, NULL) == hipErrorInvalidValue);
  return 0;
}
