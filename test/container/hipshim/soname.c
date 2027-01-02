// The ROCm 7 build is found under its soname and serves the same calls.
#include <assert.h>
#include <dlfcn.h>
#include <stddef.h>

typedef int (*managed_fn)(void **, size_t, unsigned);
typedef int (*free_fn)(void *);

int main(void) {
  void *lib = dlopen("libamdhip64.so.7", RTLD_NOW);
  assert(lib);
  managed_fn managed = (managed_fn)dlsym(lib, "hipMallocManaged");
  free_fn release = (free_fn)dlsym(lib, "hipFree");
  assert(managed && release);
  void *p = NULL;
  assert(managed(&p, (size_t)300 << 30, 1) == 0 && p);
  assert(release(p) == 0);
  return 0;
}
