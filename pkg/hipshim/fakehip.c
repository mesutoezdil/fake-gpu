// fakehip: HIP device and memory calls on top of the fake-gpu state directory.
//
// Device memory is anonymous host memory mapped without reservation, so a
// 100 GB hipMalloc succeeds on a laptop and costs RAM only where it is
// touched. Each process publishes what it holds per GPU in
// <state>/hip/<host>-<pid>-<suffix>; the agent adds it to the VRAM it reports, which
// makes allocations visible in sysfs, amd-smi and the exporter. The file stays
// locked while the process lives, so the agent can tell a crash from a client.
#define _GNU_SOURCE
#include "fakehip.h"

#include <ctype.h>
#include <errno.h>
#include <dirent.h>
#include <fcntl.h>
#include <inttypes.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <sys/file.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

#define MAX_GPUS 64
#ifndef DRI_DIR
#define DRI_DIR "/dev/dri"
#endif

typedef struct {
  int card;           // index in the state directory
  size_t total;       // VRAM in bytes
  size_t other;       // VRAM in use that no HIP client holds
  size_t used;        // held by this process
  int crashed;
  char name[128];
  int domain, bus, device;            // PCI address
  int cus, gfx_target;                // gfx_target is 90402 for gfx942
  int gfx_mhz, mem_mhz;               // maximum clocks
  int render_minor;                   // 0 when the snapshot has none
  int node;                           // KFD topology node; it and the rest are 0 without one
  uint64_t unique_id;
  int lds_kib, wave_size;
  int bus_width, l2_kib;              // 0 when the snapshot has none
} gpu_t;

typedef struct block {
  void *ptr;
  size_t size;
  int gpu; // -1 for host memory, which counts against no card
  int mapped; // 1 when mmap made it, so munmap frees it
  struct block *next;
} block_t;

static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static int ready;                      // 1 once the state directory was read
static int gpu_count;                  // devices visible to this process
static gpu_t gpus[MAX_GPUS];           // by visible ordinal
static block_t *blocks;                // ponytail: linked list, O(n) lookup; hash it if a workload holds thousands of live blocks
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
  size_t n = 0;
  for (int i = 0; i < gpu_count; i++) {
    if (!gpus[i].used)
      continue;
    int line = snprintf(text + n, sizeof(text) - n, "%d %zu\n", gpus[i].card, gpus[i].used);
    if (line < 0 || (size_t)line >= sizeof(text) - n)
      break;
    n += line;
  }
  for (size_t written = 0; written < n;) {
    ssize_t rc = pwrite(usage_fd, text + written, n - written, written);
    if (rc < 0 && errno == EINTR)
      continue;
    if (rc <= 0) {
      fprintf(stderr, "fakehip: cannot publish usage: %s\n", strerror(rc < 0 ? errno : EIO));
      return;
    }
    written += (size_t)rc;
  }
  if (ftruncate(usage_fd, n))
    fprintf(stderr, "fakehip: cannot truncate usage: %s\n", strerror(errno));
}

__attribute__((destructor)) static void retire(void) {
  if (usage_fd >= 0) {
    unlink(usage_path);
    close(usage_fd);
  }
  if (shared_fd >= 0)
    close(shared_fd);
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
  ready = gpu_count = current = 0;
  pthread_mutex_unlock(&lock);
}

__attribute__((constructor)) static void watch_forks(void) {
  pthread_atfork(before_fork, after_fork, forked);
}

// open_lock opens the lock file every client shares. O_CREAT is only for the
// client that makes it: in a sticky directory Linux refuses O_CREAT on another
// user's file when fs.protected_regular is set.
static int open_lock(const char *path) {
  for (;;) {
    int fd = open(path, O_RDWR | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
    if (fd >= 0) {
      struct stat st;
      if (fstat(fd, &st) == 0 && S_ISREG(st.st_mode))
        return fd;
      close(fd);
      return -1;
    }
    if (errno != ENOENT)
      return -1;
    fd = open(path, O_RDWR | O_CREAT | O_EXCL | O_CLOEXEC, 0666);
    if (fd >= 0) {
      fchmod(fd, 0666);
      return fd;
    }
    if (errno != EEXIST)
      return -1;
  }
}

static int shared_lock(int operation) {
  if (shared_fd < 0)
    return 0;
  int rc;
  do {
    rc = flock(shared_fd, operation);
  } while (rc && errno == EINTR);
  return rc;
}

static int number(const char *text, size_t max, size_t *value) {
  text += strspn(text, " \t");
  if (!isdigit((unsigned char)*text))
    return 0;
  char *end;
  errno = 0;
  uintmax_t v = strtoumax(text, &end, 10);
  if (errno || v > max || (*end && !isspace((unsigned char)*end)))
    return 0;
  *value = (size_t)v;
  return 1;
}

// read_card loads one snapshot; pkg/smistate documents its rows. The used figure
// of the first one includes HIP clients as of the last tick, so what others
// use comes from the other_vram line.
static int read_card(int card, gpu_t *g) {
  char path[512], status[32] = "";
  snprintf(path, sizeof(path), "%s/smi/gpu%d", state_dir(), card);
  FILE *f = fopen(path, "r");
  if (!f)
    return 0;
  *g = (gpu_t){.card = card};
  size_t total = 0, other = 0;
  char line[256];
  int offset = 0;
  int ok = fgets(line, sizeof(line), f) && sscanf(line, "%*s %*s %*s %*s %*s %n", &offset) >= 0 &&
           offset > 0 && number(line + offset, SIZE_MAX >> 20, &total) &&
           fscanf(f, "%127[^\n]", g->name) == 1;
  if (!ok) {
    fclose(f);
    return 0;
  }
  // a name longer than the buffer must not leak into the next row
  int skipped = fscanf(f, "%*[^\n]");
  (void)skipped;
  int rest = fscanf(f, "%*s %x:%x:%x.%*x %31s %*d %*d %*d %d %d %d %d %d", (unsigned *)&g->domain,
                    (unsigned *)&g->bus, (unsigned *)&g->device, status, &g->cus, &g->gfx_target,
                    &g->render_minor, &g->gfx_mhz, &g->mem_mhz);
  (void)rest; // older snapshots end earlier
  while (fgets(line, sizeof(line), f)) {
    if (!strncmp(line, "other_vram ", 11))
      number(line + 11, SIZE_MAX >> 20, &other);
    else if (sscanf(line, "vram_bit_width %d", &g->bus_width) != 1)
      sscanf(line, "l2_cache_kb %d", &g->l2_kib);
  }
  fclose(f);
  g->total = total << 20;
  g->other = other > total ? g->total : other << 20;
  g->crashed = !strcmp(status, "crashed");
  return 1;
}

// allocated sums what live clients hold on a card, this one included. Called
// with the shared lock held.
static size_t allocated(int gpu) {
  if (shared_fd < 0)
    return gpus[gpu].used;
  char dir[512], path[1024];
  snprintf(dir, sizeof(dir), "%s/hip", state_dir());
  DIR *d = opendir(dir);
  if (!d)
    return gpus[gpu].used;
  size_t sum = usage_fd < 0 ? gpus[gpu].used : 0; // no file to find it in
  struct dirent *entry;
  while ((entry = readdir(d))) {
    if (entry->d_name[0] == '.')
      continue;
    snprintf(path, sizeof(path), "%s/%s", dir, entry->d_name);
    // Any user can put anything here: never follow a link or wait on a FIFO.
    int fd = open(path, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
    struct stat st;
    FILE *f = fd >= 0 && fstat(fd, &st) == 0 && S_ISREG(st.st_mode) ? fdopen(fd, "r") : NULL;
    if (!f) {
      if (fd >= 0)
        close(fd);
      continue;
    }
    if (flock(fileno(f), LOCK_EX | LOCK_NB) == 0) {
      unlink(path);
    } else if (errno == EWOULDBLOCK) {
      int card;
      size_t bytes;
      while (fscanf(f, "%d %zu", &card, &bytes) == 2)
        if (card == gpus[gpu].card) {
          size_t room = gpus[gpu].total - sum;
          sum += bytes > room ? room : bytes;
        }
    }
    fclose(f);
  }
  closedir(d);
  return sum;
}

// kfd_node fills in what the KFD topology says about a card.
static void kfd_node(gpu_t *g) {
  for (int node = 0;; node++) { // CPU nodes come first, one per NUMA node
    char path[512], key[64], value[64];
    unsigned long long unique_id = 0;
    int minor = 0, lds = 0, wave = 0;
    snprintf(path, sizeof(path), "%s/sys/class/kfd/kfd/topology/nodes/%d/properties", state_dir(), node);
    FILE *f = fopen(path, "r");
    if (!f)
      return;
    while (fscanf(f, "%63s %63s", key, value) == 2) {
      if (!strcmp(key, "drm_render_minor"))
        minor = atoi(value);
      else if (!strcmp(key, "lds_size_in_kb"))
        lds = atoi(value);
      else if (!strcmp(key, "wave_front_size"))
        wave = atoi(value);
      else if (!strcmp(key, "unique_id"))
        unique_id = strtoull(value, NULL, 0);
    }
    fclose(f);
    if (minor == g->render_minor) {
      g->node = node;
      g->unique_id = unique_id;
      g->lds_kib = lds;
      g->wave_size = wave;
      return;
    }
  }
}

// next_token copies the text up to the next comma and steps over it. A token
// that does not fit is no valid device either way.
static int next_token(const char **list, char tok[32]) {
  if (!**list)
    return 0;
  size_t n = strcspn(*list, ",");
  snprintf(tok, 32, "%.*s", n < 32 ? (int)n : 1, n < 32 ? *list : "?");
  *list += n + ((*list)[n] == ',');
  return 1;
}

static int listed(const int *list, int n, int value) {
  for (int i = 0; i < n; i++)
    if (list[i] == value)
      return 1;
  return 0;
}

// rocr_index resolves one ROCR_VISIBLE_DEVICES token the way ROCr's RvdFilter
// does: an index in any base strtol knows, or the start of exactly one UUID.
static int rocr_index(const char *tok, const gpu_t *all, int count) {
  if (toupper((unsigned char)*tok) != 'G') {
    char *end;
    long index = strtol(tok, &end, 0);
    return !*end && index >= 0 && index < count ? (int)index : -1;
  }
  size_t len = strlen(tok);
  int found = -1;
  for (int i = 0; i < count && len >= 5; i++) {
    char uuid[32];
    snprintf(uuid, sizeof(uuid), "GPU-%016llx", (unsigned long long)all[i].unique_id);
    if (!all[i].unique_id || strncasecmp(tok, uuid, len))
      continue;
    if (found >= 0)
      return -1;
    found = i;
  }
  return found;
}

static char *trim(char *s) {
  while (isspace((unsigned char)*s))
    s++;
  for (size_t n = strlen(s); n && isspace((unsigned char)s[n - 1]); n--)
    s[n - 1] = 0;
  return s;
}

// rocr_filter lists the cards ROCr would surface. Unset means all, empty means
// none, and the first token that is invalid or repeated ends the list. An empty
// token before the end makes hsa_init fail, which leaves none.
static int rocr_filter(const gpu_t *all, int count, int *cards) {
  const char *list = getenv("ROCR_VISIBLE_DEVICES");
  int n = 0;
  if (!list) {
    for (; n < count; n++)
      cards[n] = n;
    return n;
  }
  char tok[32];
  while (n < count && next_token(&list, tok)) {
    char *name = trim(tok);
    if (!*name)
      return 0;
    int index = rocr_index(name, all, count);
    if (index < 0 || listed(cards, n, index))
      break;
    cards[n++] = index;
  }
  return n;
}

// hip_index resolves one HIP_VISIBLE_DEVICES token among the cards ROCr left: a
// plain decimal index, or any part of a UUID that contains "GPU-".
static int hip_index(const char *tok, const gpu_t *all, const int *cards, int count) {
  for (int i = 0; i < count; i++) {
    char text[32];
    snprintf(text, sizeof(text), "%d", i);
    if (!strcmp(tok, text))
      return i;
    snprintf(text, sizeof(text), "GPU-%016llx", (unsigned long long)all[cards[i]].unique_id);
    if (all[cards[i]].unique_id && strstr(tok, "GPU-") && strstr(text, tok))
      return i;
  }
  return -1;
}

// hip_filter narrows and reorders what ROCr left, as HIP does in
// rocdevice.cpp: an invalid token ends the list, a repeated one is skipped.
static int hip_filter(const gpu_t *all, int *cards, int count) {
  const char *list = getenv("HIP_VISIBLE_DEVICES");
  if (!list || !*list)
    list = getenv("CUDA_VISIBLE_DEVICES");
  if (!list || !*list)
    return count;
  int chosen[MAX_GPUS], n = 0, index;
  char tok[32];
  while (next_token(&list, tok) && (index = hip_index(tok, all, cards, count)) >= 0)
    if (!listed(chosen, n, cards[index]))
      chosen[n++] = cards[index];
  memcpy(cards, chosen, sizeof(*cards) * (size_t)n);
  return n;
}

// reachable drops the cards whose render node the container was not given, as
// ROCr does with a node it cannot open. FAKE_GPU marks a container the NRI plugin
// prepared; elsewhere /dev/dri may be missing or belong to real GPUs.
static int reachable(gpu_t *all, int count) {
  if (!getenv("FAKE_GPU"))
    return count;
  int n = 0;
  for (int i = 0; i < count; i++) {
    char path[64];
    snprintf(path, sizeof(path), DRI_DIR "/renderD%d", all[i].render_minor);
    if (!access(path, F_OK))
      all[n++] = all[i];
  }
  return n;
}

// load reads the device list once. Called with the lock held.
static hipError_t load(void) {
  if (ready)
    return gpu_count ? hipSuccess : hipErrorNoDevice;
  char path[512];
  snprintf(path, sizeof(path), "%s/smi/count", state_dir());
  FILE *f = fopen(path, "r");
  if (!f)
    return hipErrorNoDevice;
  size_t size = 0;
  char line[64];
  int valid = fgets(line, sizeof(line), f) && number(line, MAX_GPUS, &size);
  fclose(f);
  if (!valid)
    return hipErrorNoDevice;
  int count = (int)size;
  static gpu_t all[MAX_GPUS];
  for (int i = 0; i < count; i++) {
    if (!read_card(i, &all[i]))
      return hipErrorNoDevice;
    if (all[i].render_minor)
      kfd_node(&all[i]);
  }
  count = reachable(all, count);
  int cards[MAX_GPUS];
  gpu_count = hip_filter(all, cards, rocr_filter(all, count, cards));
  for (int i = 0; i < gpu_count; i++)
    gpus[i] = all[cards[i]];
  ready = count > 0;
  if (!gpu_count)
    return hipErrorNoDevice;

  char host[64] = "host";
  gethostname(host, sizeof(host) - 1);
  for (char *c = host; *c; c++)
    if (*c == '/' || (c == host && *c == '.'))
      *c = '_';
  snprintf(path, sizeof(path), "%s/hip", state_dir());
  mkdir(path, 01777);
  snprintf(path, sizeof(path), "%s/hip/.lock", state_dir());
  shared_fd = open_lock(path);
  if (shared_fd < 0)
    return hipSuccess;
  if (shared_lock(LOCK_EX)) {
    close(shared_fd);
    shared_fd = -1;
    return hipSuccess;
  }
  char pending[sizeof(usage_path)];
  int suffix = snprintf(pending, sizeof(pending), "%s/hip/.", state_dir());
  if (suffix > 0 && (size_t)suffix < sizeof(pending)) {
    int length = snprintf(pending + suffix, sizeof(pending) - (size_t)suffix, "%s-%d-XXXXXX", host, (int)getpid());
    if (length > 0 && (size_t)length < sizeof(pending) - (size_t)suffix)
      usage_fd = mkostemp(pending, O_CLOEXEC);
    if (usage_fd >= 0) {
      snprintf(usage_path, sizeof(usage_path), "%.*s%s", suffix - 1, pending, pending + suffix);
      if (fchmod(usage_fd, 0644) || flock(usage_fd, LOCK_EX | LOCK_NB) || link(pending, usage_path)) {
        close(usage_fd);
        usage_fd = -1;
      }
      unlink(pending);
    }
  } // without a writable state directory the calls still work, unreported
  shared_lock(LOCK_UN);
  return hipSuccess;
}

// available re-reads the current card and returns its free VRAM. Called with the
// shared lock held.
static size_t available(gpu_t *now) {
  const gpu_t *g = &gpus[current];
  if (!read_card(g->card, now))
    *now = *g;
  size_t left = g->total - allocated(current);
  return now->other < left ? left - now->other : 0;
}

// ENTER comes before any argument check: without a device HIP answers every call
// with hipErrorNoDevice.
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
  ENTER();
  LEAVE(flags ? hipErrorInvalidValue : hipSuccess);
}

hipError_t hipGetDeviceCount(int *count) {
  if (!count)
    return fail(hipErrorInvalidValue);
  pthread_mutex_lock(&lock);
  hipError_t status = load();
  *count = gpu_count;
  LEAVE(status);
}

hipError_t hipSetDevice(int id) {
  ENTER();
  if (id < 0 || id >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  current = id;
  LEAVE(hipSuccess);
}

hipError_t hipGetDevice(int *id) {
  ENTER();
  if (!id)
    LEAVE(hipErrorInvalidValue);
  *id = current;
  LEAVE(hipSuccess);
}

hipError_t hipDeviceGet(hipDevice_t *device, int ordinal) {
  ENTER();
  if (!device)
    LEAVE(hipErrorInvalidValue);
  if (ordinal < 0 || ordinal >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  *device = ordinal;
  LEAVE(hipSuccess);
}

hipError_t hipDeviceGetName(char *name, int len, hipDevice_t device) {
  ENTER();
  if (device < 0 || device >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  if (!name || len <= 0)
    LEAVE(hipErrorInvalidValue);
  snprintf(name, (size_t)len, "%s", gpus[device].name);
  LEAVE(hipSuccess);
}

hipError_t hipDeviceTotalMem(size_t *bytes, hipDevice_t device) {
  ENTER();
  if (device < 0 || device >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  if (!bytes)
    LEAVE(hipErrorInvalidValue);
  *bytes = gpus[device].total;
  LEAVE(hipSuccess);
}

// CDNA has 64 KiB of LDS and 64-wide waves; a snapshot without KFD topology says neither.
#define DEFAULT_LDS_KIB 64
#define DEFAULT_WAVE_SIZE 64

// fill_props builds the property struct of a card. Fields neither the snapshot,
// the KFD topology nor HIP itself settles stay 0.
static void fill_props(const gpu_t *g, hipDeviceProp_t *prop) {
  int lds = (g->lds_kib ? g->lds_kib : DEFAULT_LDS_KIB) << 10;
  *prop = (hipDeviceProp_t){
      .totalGlobalMem = g->total,
      .sharedMemPerBlock = lds,
      .sharedMemPerBlockOptin = lds,
      .maxSharedMemoryPerMultiProcessor = lds,
      .warpSize = g->wave_size ? g->wave_size : DEFAULT_WAVE_SIZE,
      .maxThreadsPerBlock = 1024,
      .maxThreadsDim = {1024, 1024, 1024},
      .clockRate = g->gfx_mhz * 1000,
      .memoryClockRate = g->mem_mhz * 1000,
      .multiProcessorCount = g->cus,
      .major = g->gfx_target / 10000,
      .minor = g->gfx_target / 100 % 100,
      .pciDomainID = g->domain,
      .pciBusID = g->bus,
      .pciDeviceID = g->device,
      .multiGpuBoardGroupID = g->device,
      // hip_device.cpp: HMM, memory pools and stream priorities are on for every card.
      .unifiedAddressing = 1,
      .managedMemory = 1,
      .streamPrioritiesSupported = 1,
      .cooperativeLaunch = 1,
      .memoryPoolsSupported = 1,
      // The rest is the same for every AMD device: hip_device.cpp sets it.
      .maxGridSize = {INT32_MAX, UINT16_MAX + 1, UINT16_MAX + 1},
      .concurrentKernels = 1,
      .canMapHostMemory = 1,
      .globalL1CacheSupported = 1,
      .localL1CacheSupported = 1,
      .arch = {.hasGlobalInt32Atomics = 1,
               .hasGlobalFloatAtomicExch = 1,
               .hasSharedInt32Atomics = 1,
               .hasSharedFloatAtomicExch = 1,
               .hasFloatAtomicAdd = 1,
               .hasGlobalInt64Atomics = 1,
               .hasSharedInt64Atomics = 1,
               .hasDoubles = 1,
               .hasWarpVote = 1,
               .hasWarpBallot = 1,
               .hasWarpShuffle = 1,
               .hasThreadFenceSystem = 1,
               .has3dGrid = 1},
  };
  // maxMemAllocSize is three quarters of the heap, and HIP caps it at INT32_MAX.
  size_t max_alloc = g->total / 4 * 3 < INT32_MAX ? g->total / 4 * 3 : INT32_MAX;
  prop->memPitch = prop->totalConstMem = max_alloc;
  if (g->gfx_target / 10000 == 9) { // CDNA: 4 SIMDs, 8 waves each, 64 wide
    prop->regsPerBlock = prop->regsPerMultiprocessor = 65536;
    prop->maxThreadsPerMultiProcessor = 2048;
  }
  prop->memoryBusWidth = g->bus_width;
  prop->l2CacheSize = prop->persistingL2CacheMaxSize = g->l2_kib << 10;
  snprintf(prop->name, sizeof(prop->name), "%s", g->name);
  if (g->unique_id) { // HIP stores the hex digits, not the number
    char hex[17];
    snprintf(hex, sizeof(hex), "%016llx", (unsigned long long)g->unique_id);
    memcpy(prop->uuid.bytes, hex, sizeof(prop->uuid.bytes));
  }
  if (g->gfx_target)
    snprintf(prop->gcnArchName, sizeof(prop->gcnArchName), "gfx%d%x%x", prop->major, prop->minor, g->gfx_target % 100);
}

hipError_t hipGetDeviceProperties(hipDeviceProp_t *prop, int device) {
  ENTER();
  if (!prop)
    LEAVE(hipErrorInvalidValue);
  if (device < 0 || device >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  fill_props(&gpus[device], prop);
  LEAVE(hipSuccess);
}

// hipDeviceGetAttribute answers from the same data as the property struct. The
// numbers are those of hipDeviceAttribute_t in hip_runtime_api.h.
hipError_t hipDeviceGetAttribute(int *value, hipDeviceAttribute_t attr, int device) {
  ENTER();
  if (!value)
    LEAVE(hipErrorInvalidValue);
  if (device < 0 || device >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  hipDeviceProp_t p;
  fill_props(&gpus[device], &p);
  int v;
  switch ((int)attr) {
  case hipDeviceAttributeEccEnabled: v = p.ECCEnabled; break;
  case hipDeviceAttributeAccessPolicyMaxWindowSize: v = p.accessPolicyMaxWindowSize; break;
  case hipDeviceAttributeAsyncEngineCount: v = p.asyncEngineCount; break;
  case hipDeviceAttributeCanMapHostMemory: v = p.canMapHostMemory; break;
  case hipDeviceAttributeClockRate: v = p.clockRate; break;
  case hipDeviceAttributeComputeMode: v = p.computeMode; break;
  case hipDeviceAttributeConcurrentKernels: v = p.concurrentKernels; break;
  case hipDeviceAttributeConcurrentManagedAccess: v = p.concurrentManagedAccess; break;
  case hipDeviceAttributeCooperativeLaunch: v = p.cooperativeLaunch; break;
  case hipDeviceAttributeCooperativeMultiDeviceLaunch: v = p.cooperativeMultiDeviceLaunch; break;
  case hipDeviceAttributeDeviceOverlap: v = p.deviceOverlap; break;
  case hipDeviceAttributeGlobalL1CacheSupported: v = p.globalL1CacheSupported; break;
  case hipDeviceAttributeIntegrated: v = p.integrated; break;
  case hipDeviceAttributeIsMultiGpuBoard: v = p.isMultiGpuBoard; break;
  case hipDeviceAttributeKernelExecTimeout: v = p.kernelExecTimeoutEnabled; break;
  case hipDeviceAttributeL2CacheSize: v = p.l2CacheSize; break;
  case hipDeviceAttributeLocalL1CacheSupported: v = p.localL1CacheSupported; break;
  case hipDeviceAttributeComputeCapabilityMajor: v = p.major; break;
  case hipDeviceAttributeComputeCapabilityMinor: v = p.minor; break;
  case hipDeviceAttributeManagedMemory: v = p.managedMemory; break;
  case hipDeviceAttributeMaxBlocksPerMultiProcessor: v = p.maxBlocksPerMultiProcessor; break;
  case hipDeviceAttributeMaxBlockDimX: v = p.maxThreadsDim[0]; break;
  case hipDeviceAttributeMaxBlockDimY: v = p.maxThreadsDim[1]; break;
  case hipDeviceAttributeMaxBlockDimZ: v = p.maxThreadsDim[2]; break;
  case hipDeviceAttributeMaxGridDimX: v = p.maxGridSize[0]; break;
  case hipDeviceAttributeMaxGridDimY: v = p.maxGridSize[1]; break;
  case hipDeviceAttributeMaxGridDimZ: v = p.maxGridSize[2]; break;
  case hipDeviceAttributeMaxThreadsPerBlock: v = p.maxThreadsPerBlock; break;
  case hipDeviceAttributeMaxThreadsPerMultiProcessor: v = p.maxThreadsPerMultiProcessor; break;
  case hipDeviceAttributeMaxPitch: v = (int)p.memPitch; break;
  case hipDeviceAttributeMemoryBusWidth: v = p.memoryBusWidth; break;
  case hipDeviceAttributeMemoryClockRate: v = p.memoryClockRate; break;
  case hipDeviceAttributeMultiGpuBoardGroupID: v = p.multiGpuBoardGroupID; break;
  case hipDeviceAttributeMultiprocessorCount: v = p.multiProcessorCount; break;
  case hipDeviceAttributePageableMemoryAccess: v = p.pageableMemoryAccess; break;
  case hipDeviceAttributePciBusId: v = p.pciBusID; break;
  case hipDeviceAttributePciDeviceId: v = p.pciDeviceID; break;
  case hipDeviceAttributePciDomainId: v = p.pciDomainID; break;
  case hipDeviceAttributePersistingL2CacheMaxSize: v = p.persistingL2CacheMaxSize; break;
  case hipDeviceAttributeMaxRegistersPerBlock: v = p.regsPerBlock; break;
  case hipDeviceAttributeMaxRegistersPerMultiprocessor: v = p.regsPerMultiprocessor; break;
  case hipDeviceAttributeMaxSharedMemoryPerBlock: v = (int)p.sharedMemPerBlock; break;
  case hipDeviceAttributeSharedMemPerBlockOptin: v = (int)p.sharedMemPerBlockOptin; break;
  case hipDeviceAttributeSharedMemPerMultiprocessor: v = (int)p.sharedMemPerMultiprocessor; break;
  case hipDeviceAttributeStreamPrioritiesSupported: v = p.streamPrioritiesSupported; break;
  case hipDeviceAttributeTextureAlignment: v = (int)p.textureAlignment; break;
  case hipDeviceAttributeTotalConstantMemory: v = (int)p.totalConstMem; break;
  case hipDeviceAttributeUnifiedAddressing: v = p.unifiedAddressing; break;
  case hipDeviceAttributeWarpSize: v = p.warpSize; break;
  case hipDeviceAttributeClockInstructionRate: v = p.clockInstructionRate; break;
  case hipDeviceAttributeMaxSharedMemoryPerMultiprocessor: v = (int)p.maxSharedMemoryPerMultiProcessor; break;
  case hipDeviceAttributeIsLargeBar: v = p.isLargeBar; break;
  case hipDeviceAttributeAsicRevision: v = p.asicRevision; break;
  default: LEAVE(hipErrorInvalidValue);
  }
  *value = v;
  LEAVE(hipSuccess);
}

// linked reports whether the KFD topology has a link from one node to another.
// ROCr allows peer access over any link, xGMI or PCIe.
static int linked(int from, int to, const char *kind) {
  for (int i = 0; i <= MAX_GPUS; i++) {
    char path[512], key[64], value[64];
    snprintf(path, sizeof(path), "%s/sys/class/kfd/kfd/topology/nodes/%d/%s/%d/properties", state_dir(), from, kind, i);
    FILE *f = fopen(path, "r");
    if (!f)
      continue;
    int found = 0;
    while (!found && fscanf(f, "%63s %63s", key, value) == 2)
      found = !strcmp(key, "node_to") && atoi(value) == to;
    fclose(f);
    if (found)
      return 1;
  }
  return 0;
}

hipError_t hipDeviceCanAccessPeer(int *can, int device, int peer) {
  ENTER();
  if (!can)
    LEAVE(hipErrorInvalidValue);
  *can = 0;
  if (device == peer)
    LEAVE(hipSuccess); // before the range check, as in HIP
  if (device < 0 || device >= gpu_count || peer < 0 || peer >= gpu_count)
    LEAVE(hipErrorInvalidDevice);
  int from = gpus[device].node, to = gpus[peer].node;
  *can = from && to && (linked(from, to, "io_links") || linked(from, to, "p2p_links"));
  LEAVE(hipSuccess);
}

hipError_t hipDeviceSynchronize(void) {
  ENTER();
  LEAVE(hipSuccess);
}

hipError_t hipMemGetInfo(size_t *free_bytes, size_t *total) {
  ENTER();
  gpu_t now;
  if (shared_lock(LOCK_EX))
    LEAVE(hipErrorUnknown);
  if (total)
    *total = gpus[current].total;
  if (free_bytes)
    *free_bytes = available(&now);
  shared_lock(LOCK_UN);
  LEAVE(hipSuccess);
}

// device_alloc serves hipMalloc and what is built on it.
static hipError_t device_alloc(void **ptr, size_t size) {
  ENTER();
  if (!ptr)
    LEAVE(hipErrorInvalidValue);
  *ptr = NULL;
  if (size == 0)
    LEAVE(hipSuccess); // HIP hands back a null pointer for an empty request
  if (shared_lock(LOCK_EX))
    LEAVE(hipErrorUnknown);
  gpu_t now;
  // Out of memory is the one error HIP has for a failed allocation, so a
  // crashed card gives it too.
  if (size > available(&now) || now.crashed) {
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
  *b = (block_t){.ptr = mem, .size = size, .gpu = current, .mapped = 1, .next = blocks};
  blocks = b;
  gpus[current].used += size;
  publish();
  shared_lock(LOCK_UN);
  *ptr = mem;
  LEAVE(hipSuccess);
}

hipError_t hipMalloc(void **ptr, size_t size) { return device_alloc(ptr, size); }

// Managed memory spills to host memory when it does not fit in VRAM, so it is
// limited by no card and counts against none, like host memory.
hipError_t hipMallocManaged(void **ptr, size_t size, unsigned int flags) {
  ENTER();
  if (!ptr)
    LEAVE(hipErrorInvalidValue);
  *ptr = NULL;
  if (flags != hipMemAttachGlobal && flags != hipMemAttachHost)
    LEAVE(hipErrorInvalidValue);
  if (size == 0)
    LEAVE(hipSuccess);
  block_t *b = malloc(sizeof(*b));
  void *mem = mmap(NULL, size, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_NORESERVE, -1, 0);
  if (!b || mem == MAP_FAILED) {
    free(b);
    if (mem != MAP_FAILED)
      munmap(mem, size);
    LEAVE(hipErrorOutOfMemory);
  }
  *b = (block_t){.ptr = mem, .size = size, .gpu = -1, .mapped = 1, .next = blocks};
  blocks = b;
  *ptr = mem;
  LEAVE(hipSuccess);
}

// Pitch is the row size rounded up to 256 bytes, the alignment of AMD devices.
hipError_t hipMallocPitch(void **ptr, size_t *pitch, size_t width, size_t height) {
  if (!ptr || !pitch)
    return fail(hipErrorInvalidValue);
  size_t row = (width + 255) & ~(size_t)255;
  if (row < width || (row && height > SIZE_MAX / row)) {
    *ptr = NULL;
    return fail(hipErrorOutOfMemory);
  }
  *pitch = row;
  return device_alloc(ptr, row * height);
}

// The stream and the pool change nothing here: an allocation is complete when
// the call returns, and every pool draws on the same card.
hipError_t hipMallocAsync(void **ptr, size_t size, hipStream_t stream) {
  (void)stream;
  return device_alloc(ptr, size);
}

hipError_t hipMallocFromPoolAsync(void **ptr, size_t size, hipMemPool_t pool, hipStream_t stream) {
  (void)stream;
  if (!pool)
    return fail(hipErrorInvalidValue);
  return device_alloc(ptr, size);
}

// Both frees take either kind of memory, as in HIP.
hipError_t hipFree(void *ptr) {
  ENTER();
  if (!ptr)
    LEAVE(hipSuccess);
  for (block_t **at = &blocks; *at; at = &(*at)->next) {
    block_t *b = *at;
    if (b->ptr != ptr)
      continue;
    if (b->gpu < 0) {
      if (b->mapped && munmap(b->ptr, b->size))
        LEAVE(hipErrorUnknown);
      *at = b->next;
      if (!b->mapped)
        free(b->ptr);
    } else {
      if (shared_lock(LOCK_EX))
        LEAVE(hipErrorUnknown);
      if (munmap(b->ptr, b->size)) {
        shared_lock(LOCK_UN);
        LEAVE(hipErrorUnknown);
      }
      *at = b->next;
      gpus[b->gpu].used -= b->size;
      publish();
      shared_lock(LOCK_UN);
    }
    free(b);
    LEAVE(hipSuccess);
  }
  LEAVE(hipErrorInvalidValue);
}

hipError_t hipFreeAsync(void *ptr, hipStream_t stream) {
  (void)stream;
  return hipFree(ptr);
}

hipError_t hipHostFree(void *ptr) { return hipFree(ptr); }

hipError_t hipHostMalloc(void **ptr, size_t size, unsigned int flags) {
  ENTER();
  if (!ptr)
    LEAVE(hipErrorInvalidValue);
  *ptr = NULL;
  if (size == 0)
    LEAVE(hipSuccess);
  if ((flags & hipHostMallocCoherent) && (flags & hipHostMallocNonCoherent))
    LEAVE(hipErrorInvalidValue);
  block_t *b = malloc(sizeof(*b));
  void *mem = malloc(size);
  if (!b || !mem) {
    free(b);
    free(mem);
    LEAVE(hipErrorOutOfMemory);
  }
  *b = (block_t){.ptr = mem, .size = size, .gpu = -1, .next = blocks};
  blocks = b;
  *ptr = mem;
  LEAVE(hipSuccess);
}

// room distinguishes unknown pointers from a known allocation's end.
static size_t room(const void *ptr, int *known) {
  if (known)
    *known = 0;
  for (block_t *b = blocks; b; b = b->next) {
    size_t offset = (uintptr_t)ptr - (uintptr_t)b->ptr; // wraps, so past the size, when ptr is below the block
    if (known && offset <= b->size)
      *known = 1;
    if (offset < b->size)
      return b->size - offset;
  }
  return 0;
}

hipError_t hipMemcpy(void *dst, const void *src, size_t n, hipMemcpyKind kind) {
  ENTER();
  if (n == 0)
    LEAVE(hipSuccess);
  if (!dst || !src)
    LEAVE(hipErrorInvalidValue);
  if ((unsigned)kind > hipMemcpyDefault && kind != hipMemcpyDeviceToDeviceNoCU)
    LEAVE(hipErrorInvalidMemcpyDirection);
  int dst_known, src_known;
  size_t to = room(dst, &dst_known), from = room(src, &src_known);
  if ((dst_known && n > to) || (src_known && n > from))
    LEAVE(hipErrorInvalidValue);
  // Between two plain host pointers only these two kinds are valid; the others
  // need XNACK, which amdgpu leaves off by default.
  if (!to && !from && kind != hipMemcpyHostToHost && kind != hipMemcpyDefault)
    LEAVE(hipErrorInvalidValue);
  memmove(dst, src, n); // device memory is host memory here, so every direction is one copy
  LEAVE(hipSuccess);
}

// fill writes count copies of a value of the given width.
static hipError_t fill(void *dst, const void *value, size_t width, size_t count) {
  ENTER();
  if (count > room(dst, NULL) / width) // plain host memory has no room either
    LEAVE(hipErrorInvalidValue);
  if (width == 1 && count)
    memset(dst, *(const unsigned char *)value, count);
  else
    for (size_t i = 0; i < count; i++)
      memcpy((char *)dst + i * width, value, width);
  LEAVE(hipSuccess);
}

hipError_t hipMemset(void *dst, int value, size_t n) { return hipMemsetD8(dst, (unsigned char)value, n); }
hipError_t hipMemsetD8(hipDeviceptr_t dst, unsigned char value, size_t n) { return fill(dst, &value, 1, n); }
hipError_t hipMemsetD16(hipDeviceptr_t dst, unsigned short value, size_t n) { return fill(dst, &value, 2, n); }
hipError_t hipMemsetD32(hipDeviceptr_t dst, int value, size_t n) { return fill(dst, &value, 4, n); }

// Device and host share one address space here, as pinned memory does on AMD.
hipError_t hipHostGetDevicePointer(void **device_ptr, void *host_ptr, unsigned int flags) {
  ENTER();
  if (!device_ptr || flags || !room(host_ptr, NULL))
    LEAVE(hipErrorInvalidValue);
  *device_ptr = host_ptr;
  LEAVE(hipSuccess);
}

hipError_t hipGetLastError(void) {
  hipError_t e = last;
  last = hipSuccess;
  return e;
}

hipError_t hipPeekAtLastError(void) { return last; }

static const struct {
  hipError_t code;
  const char *name, *text;
} errors[] = {
    {hipSuccess, "hipSuccess", "no error"},
    {hipErrorInvalidValue, "hipErrorInvalidValue", "invalid argument"},
    {hipErrorOutOfMemory, "hipErrorOutOfMemory", "out of memory"},
    {hipErrorNotInitialized, "hipErrorNotInitialized", "initialization error"},
    {hipErrorInvalidMemcpyDirection, "hipErrorInvalidMemcpyDirection", "invalid copy direction for memcpy"},
    {hipErrorNoDevice, "hipErrorNoDevice", "no ROCm-capable device is detected"},
    {hipErrorInvalidDevice, "hipErrorInvalidDevice", "invalid device ordinal"},
    {hipErrorNotSupported, "hipErrorNotSupported", "operation not supported"},
};

const char *hipGetErrorName(hipError_t e) {
  for (size_t i = 0; i < sizeof(errors) / sizeof(errors[0]); i++)
    if (errors[i].code == e)
      return errors[i].name;
  return "hipErrorUnknown";
}

const char *hipGetErrorString(hipError_t e) {
  for (size_t i = 0; i < sizeof(errors) / sizeof(errors[0]); i++)
    if (errors[i].code == e)
      return errors[i].text;
  return "unknown error";
}
