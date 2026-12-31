// fakehip: HIP device and memory calls on top of the fake-gpu state directory.
//
// Device memory is anonymous host memory mapped without reservation, so a
// 100 GB hipMalloc succeeds on a laptop and costs RAM only where it is
// touched. Each process publishes what it holds per GPU in
// <state>/hip/<host>-<pid>; the agent adds that to the VRAM it reports, which
// makes allocations visible in sysfs, amd-smi and the exporter. The file stays
// locked while the process lives, so the agent can tell a crash from a client.
#define _GNU_SOURCE
#include "fakehip.h"

#include <errno.h>
#include <fcntl.h>
#include <dirent.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/file.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

#define MAX_GPUS 64

typedef struct block {
  void *ptr;
  size_t size;
  int gpu;
  struct block *next;
} block_t;

static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static int ready;                      // 1 once the state directory was read
static int gpu_count;                  // devices visible to this process
static int physical[MAX_GPUS];         // visible ordinal -> fake-gpu index
static size_t total_bytes[MAX_GPUS];   // by visible ordinal
static size_t used_bytes[MAX_GPUS];    // held by this process
static char names[MAX_GPUS][128];
static block_t *blocks;                // ponytail: linked list, O(n) free; hash it if a workload holds thousands of live blocks
static int usage_fd = -1;
static int shared_fd = -1;
static char usage_path[512];
static _Thread_local int current;      // device selected with hipSetDevice
static _Thread_local hipError_t last = hipSuccess;

static const char *state_dir(void) {
  const char *dir = getenv("FAKE_GPU_STATE_DIR");
  return dir ? dir : "/var/lib/fake-gpu";
}

static hipError_t fail(hipError_t e) {
  if (e != hipSuccess)
    last = e;
  return e;
}

// publish rewrites this process's usage file. Called with the lock held.
static void publish(void) {
  if (usage_fd < 0)
    return;
  char text[MAX_GPUS * 40];
  int n = 0;
  for (int i = 0; i < gpu_count; i++)
    if (used_bytes[i])
      n += snprintf(text + n, sizeof(text) - n, "%d %zu\n", physical[i], used_bytes[i]);
  if (ftruncate(usage_fd, 0) == 0 && n > 0 && pwrite(usage_fd, text, n, 0) != n)
    fprintf(stderr, "fakehip: cannot publish usage: %s\n", strerror(errno));
}

__attribute__((destructor)) static void retire(void) {
  if (usage_fd >= 0)
    unlink(usage_path);
}

static void before_fork(void) { pthread_mutex_lock(&lock); }
static void after_fork(void) { pthread_mutex_unlock(&lock); }

// A forked child holds none of its parent's device memory, and the inherited
// descriptors share the parent's file locks. Dropping them makes the child
// register as a client of its own on its next call.
static void forked(void) {
  if (usage_fd >= 0)
    close(usage_fd);
  if (shared_fd >= 0)
    close(shared_fd);
  usage_fd = shared_fd = -1;
  while (blocks) {
    block_t *b = blocks;
    blocks = b->next;
    free(b);
  }
  memset(used_bytes, 0, sizeof(used_bytes));
  ready = gpu_count = current = 0;
  pthread_mutex_unlock(&lock);
}

__attribute__((constructor)) static void watch_forks(void) {
  pthread_atfork(before_fork, after_fork, forked);
}

static void shared_lock(int operation) {
  if (shared_fd >= 0)
    while (flock(shared_fd, operation) && errno == EINTR) {}
}

// Count only live clients while holding the shared directory lock.
static size_t allocated(int gpu) {
  if (shared_fd < 0)
    return used_bytes[gpu];
  char dir[512], path[1024];
  snprintf(dir, sizeof(dir), "%s/hip", state_dir());
  DIR *d = opendir(dir);
  if (!d)
    return used_bytes[gpu];
  size_t sum = 0;
  struct dirent *entry;
  while ((entry = readdir(d))) {
    if (entry->d_name[0] == '.')
      continue;
    snprintf(path, sizeof(path), "%s/%s", dir, entry->d_name);
    FILE *f = fopen(path, "r");
    if (!f)
      continue;
    if (flock(fileno(f), LOCK_EX | LOCK_NB) == 0) {
      unlink(path);
    } else if (errno == EWOULDBLOCK) {
      int physical_gpu;
      size_t bytes;
      while (fscanf(f, "%d %zu", &physical_gpu, &bytes) == 2)
        if (physical_gpu == physical[gpu]) {
          size_t room = total_bytes[gpu] - sum;
          sum += bytes > room ? room : bytes;
        }
    }
    fclose(f);
  }
  closedir(d);
  return sum;
}

// load reads the device list once. Called with the lock held.
static hipError_t load(void) {
  if (ready)
    return gpu_count ? hipSuccess : hipErrorNoDevice;
  ready = 1;
  char path[512];
  snprintf(path, sizeof(path), "%s/smi/count", state_dir());
  FILE *f = fopen(path, "r");
  int all = 0;
  if (!f || fscanf(f, "%d", &all) != 1 || all < 1 || all > MAX_GPUS) {
    if (f)
      fclose(f);
    return hipErrorNoDevice;
  }
  fclose(f);

  // HIP_VISIBLE_DEVICES narrows and reorders the devices, as in real HIP.
  int chosen[MAX_GPUS], n = 0;
  const char *visible = getenv("HIP_VISIBLE_DEVICES");
  if (visible && *visible) {
    const char *tok = visible;
    while (*tok && n < MAX_GPUS) {
      char *end;
      errno = 0;
      long idx = strtol(tok, &end, 10);
      if (errno || end == tok || (*end && *end != ',') || idx < 0 || idx >= all)
        break;
      char canonical[16];
      int len = snprintf(canonical, sizeof(canonical), "%ld", idx);
      if (end - tok != len || strncmp(tok, canonical, (size_t)len))
        break;
      int duplicate = 0;
      for (int i = 0; i < n; i++)
        if (chosen[i] == idx)
          duplicate = 1;
      if (!duplicate)
        chosen[n++] = (int)idx;
      if (!*end)
        break;
      tok = end + 1;
    }
  } else {
    for (; n < all; n++)
      chosen[n] = n;
  }

  for (int i = 0; i < n; i++) {
    snprintf(path, sizeof(path), "%s/smi/gpu%d", state_dir(), chosen[i]);
    if (!(f = fopen(path, "r")))
      continue;
    int v[9];
    char name[128] = "";
    if (fscanf(f, "%d %d %d %d %d %d %d %d %d\n%127[^\n]", &v[0], &v[1], &v[2], &v[3], &v[4], &v[5], &v[6],
               &v[7], &v[8], name) == 10) {
      physical[gpu_count] = chosen[i];
      total_bytes[gpu_count] = (size_t)v[5] << 20; // sixth value is total VRAM in MiB
      snprintf(names[gpu_count], sizeof(names[0]), "%s", name);
      gpu_count++;
    }
    fclose(f);
  }
  if (!gpu_count)
    return hipErrorNoDevice;

  char host[64] = "host";
  gethostname(host, sizeof(host) - 1);
  snprintf(path, sizeof(path), "%s/hip", state_dir());
  mkdir(path, 0777);
  snprintf(path, sizeof(path), "%s/hip/.lock", state_dir());
  shared_fd = open(path, O_RDWR | O_CREAT | O_CLOEXEC, 0666);
  if (shared_fd >= 0)
    fchmod(shared_fd, 0666);
  shared_lock(LOCK_EX);
  snprintf(usage_path, sizeof(usage_path), "%s/hip/%s-%d-XXXXXX", state_dir(), host, (int)getpid());
  usage_fd = mkostemp(usage_path, O_CLOEXEC);
  if (usage_fd >= 0) {
    fchmod(usage_fd, 0644);
    if (flock(usage_fd, LOCK_EX | LOCK_NB)) {
      close(usage_fd);
      usage_fd = -1;
      unlink(usage_path);
    }
  } // without a writable state directory the calls still work, unreported
  shared_lock(LOCK_UN);
  return hipSuccess;
}

#define ENTER()                                                                                              \
  pthread_mutex_lock(&lock);                                                                                 \
  hipError_t init_status = load();                                                                           \
  if (init_status != hipSuccess) {                                                                           \
    pthread_mutex_unlock(&lock);                                                                             \
    return fail(init_status);                                                                                \
  }
#define LEAVE(e)                                                                                             \
  do {                                                                                                       \
    pthread_mutex_unlock(&lock);                                                                             \
    return fail(e);                                                                                          \
  } while (0)

hipError_t hipInit(unsigned int flags) {
  (void)flags;
  ENTER();
  LEAVE(hipSuccess);
}

hipError_t hipGetDeviceCount(int *count) {
  if (!count)
    return fail(hipErrorInvalidValue);
  pthread_mutex_lock(&lock);
  load();
  *count = gpu_count; // zero devices is an answer, not an error
  pthread_mutex_unlock(&lock);
  return hipSuccess;
}

hipError_t hipSetDevice(int id) {
  ENTER();
  if (id < 0 || id >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  current = id;
  LEAVE(hipSuccess);
}

hipError_t hipGetDevice(int *id) {
  if (!id)
    return fail(hipErrorInvalidValue);
  ENTER();
  *id = current;
  LEAVE(hipSuccess);
}

hipError_t hipDeviceGet(hipDevice_t *device, int ordinal) {
  if (!device)
    return fail(hipErrorInvalidValue);
  ENTER();
  if (ordinal < 0 || ordinal >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  *device = ordinal;
  LEAVE(hipSuccess);
}

hipError_t hipDeviceGetName(char *name, int len, hipDevice_t device) {
  if (!name || len <= 0)
    return fail(hipErrorInvalidValue);
  ENTER();
  if (device < 0 || device >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  snprintf(name, (size_t)len, "%s", names[device]);
  LEAVE(hipSuccess);
}

hipError_t hipDeviceTotalMem(size_t *bytes, hipDevice_t device) {
  if (!bytes)
    return fail(hipErrorInvalidValue);
  ENTER();
  if (device < 0 || device >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  *bytes = total_bytes[device];
  LEAVE(hipSuccess);
}

hipError_t hipDeviceSynchronize(void) {
  ENTER();
  LEAVE(hipSuccess);
}

hipError_t hipMemGetInfo(size_t *free_bytes, size_t *total) {
  ENTER();
  shared_lock(LOCK_EX);
  if (total)
    *total = total_bytes[current];
  if (free_bytes)
    *free_bytes = total_bytes[current] - allocated(current);
  shared_lock(LOCK_UN);
  LEAVE(hipSuccess);
}

hipError_t hipMalloc(void **ptr, size_t size) {
  if (!ptr)
    return fail(hipErrorInvalidValue);
  *ptr = NULL;
  ENTER();
  if (size == 0)
    LEAVE(hipSuccess); // HIP hands back a null pointer for an empty request
  shared_lock(LOCK_EX);
  if (size > total_bytes[current] - allocated(current)) {
    shared_lock(LOCK_UN);
    LEAVE(hipErrorOutOfMemory);
  }
  block_t *b = malloc(sizeof(*b));
  void *mem = mmap(NULL, size, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_NORESERVE, -1, 0);
  if (!b || mem == MAP_FAILED) {
    free(b);
    if (mem != MAP_FAILED)
      munmap(mem, size);
    shared_lock(LOCK_UN);
    LEAVE(hipErrorOutOfMemory);
  }
  *b = (block_t){.ptr = mem, .size = size, .gpu = current, .next = blocks};
  blocks = b;
  used_bytes[current] += size;
  publish();
  shared_lock(LOCK_UN);
  *ptr = mem;
  LEAVE(hipSuccess);
}

hipError_t hipFree(void *ptr) {
  if (!ptr)
    return hipSuccess;
  ENTER();
  for (block_t **at = &blocks; *at; at = &(*at)->next) {
    block_t *b = *at;
    if (b->ptr != ptr)
      continue;
    *at = b->next;
    shared_lock(LOCK_EX);
    used_bytes[b->gpu] -= b->size;
    munmap(b->ptr, b->size);
    free(b);
    publish();
    shared_lock(LOCK_UN);
    LEAVE(hipSuccess);
  }
  LEAVE(hipErrorInvalidValue);
}

hipError_t hipHostMalloc(void **ptr, size_t size, unsigned int flags) {
  (void)flags;
  if (!ptr)
    return fail(hipErrorInvalidValue);
  *ptr = size ? malloc(size) : NULL;
  return fail(size && !*ptr ? hipErrorOutOfMemory : hipSuccess);
}

hipError_t hipHostFree(void *ptr) {
  free(ptr);
  return hipSuccess;
}

hipError_t hipMemcpy(void *dst, const void *src, size_t n, hipMemcpyKind kind) {
  if (n && (!dst || !src))
    return fail(hipErrorInvalidValue);
  if (kind < hipMemcpyHostToHost || kind > hipMemcpyDefault)
    return fail(hipErrorInvalidValue);
  memmove(dst, src, n); // device memory is host memory here, so every direction is one copy
  return hipSuccess;
}

hipError_t hipMemset(void *dst, int value, size_t n) {
  if (n && !dst)
    return fail(hipErrorInvalidValue);
  memset(dst, value, n);
  return hipSuccess;
}

hipError_t hipGetLastError(void) {
  hipError_t e = last;
  last = hipSuccess;
  return e;
}

hipError_t hipPeekAtLastError(void) { return last; }

const char *hipGetErrorName(hipError_t e) {
  switch (e) {
  case hipSuccess: return "hipSuccess";
  case hipErrorInvalidValue: return "hipErrorInvalidValue";
  case hipErrorOutOfMemory: return "hipErrorOutOfMemory";
  case hipErrorNotInitialized: return "hipErrorNotInitialized";
  case hipErrorNoDevice: return "hipErrorNoDevice";
  case hipErrorInvalidDevice: return "hipErrorInvalidDevice";
  case hipErrorNotSupported: return "hipErrorNotSupported";
  default: return "hipErrorUnknown";
  }
}

const char *hipGetErrorString(hipError_t e) { return hipGetErrorName(e); }
