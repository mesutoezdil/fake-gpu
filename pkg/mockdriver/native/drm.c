// The part of libdrm_amdgpu that capacity probes call, answered from the
// agent's state directory instead of the kernel.
//
// A file descriptor names a GPU by its device number: the major the agent
// wrote to device-major, and the minor of a DRM card or render node. All other
// facts come from smi/gpuN, whose rows pkg/smistate documents. It is read
// again for every query, so usage and faults are current.
#include <amdgpu.h>
#include <amdgpu_drm.h>

#include <errno.h>
#include <limits.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/sysmacros.h>

#define API __attribute__((visibility("default")))

enum { MAX_GPUS = 64, FIRST_RENDER_MINOR = 128 };

struct amdgpu_device {
  int index;
  char name[256];
};

struct gpu {
  char name[256], bdf[256];
  uint32_t device_id, compute_units;
  uint64_t vram, used; // bytes
  int failed;
};

static FILE *open_state(const char *file) {
  const char *root = getenv("FAKE_GPU_STATE_DIR");
  char path[PATH_MAX];
  int n = snprintf(path, sizeof(path), "%s/%s", root && *root ? root : "/var/lib/fake-gpu", file);
  return n < (int)sizeof(path) ? fopen(path, "re") : NULL;
}

// read_snapshot fills g, or fails with ENODEV for a GPU that is absent and EIO
// for a snapshot it cannot parse.
static int read_snapshot(int index, struct gpu *g) {
  char file[32], row[6][256], status[32];
  snprintf(file, sizeof(file), "smi/gpu%d", index);
  FILE *f = open_state(file);
  if (!f)
    return -ENODEV;
  int rows = 0;
  while (rows < 6 && fgets(row[rows], sizeof(row[rows]), f))
    rows++;
  fclose(f);

  unsigned long long used, total, uncorrectable;
  if (rows < 6 || sscanf(row[0], "%*d %*d %*d %*d %llu %llu %llu", &used, &total, &uncorrectable) != 3 ||
      sscanf(row[4], "%31s", status) != 1 || sscanf(row[5], "%u %u", &g->device_id, &g->compute_units) != 2 ||
      total > UINT64_MAX >> 20 || used > total)
    return -EIO;
  // The same rule as ras/fatal_error in the agent's sysfs tree.
  g->failed = !strcmp(status, "crashed") || uncorrectable;
  row[1][strcspn(row[1], "\n")] = 0;
  strcpy(g->name, row[1]);
  strcpy(g->bdf, row[3]);
  g->vram = (uint64_t)total << 20;
  g->used = (uint64_t)used << 20;
  return 0;
}

// load fills g with the whole card, also when index is one partition of it:
// amdgpu sends the ioctls of every partition node to the card's own device.
// It fails like read_snapshot, and with ENODEV after a fatal fault.
static int load(int index, struct gpu *g) {
  int err = read_snapshot(index, g);
  if (err || g->failed)
    return err ? err : -ENODEV;
  struct gpu other;
  for (int i = 0; i < MAX_GPUS && (err = read_snapshot(i, &other)) != -ENODEV; i++) {
    if (err)
      return err;
    if (i == index || strcmp(other.bdf, g->bdf))
      continue;
    g->compute_units += other.compute_units;
    g->vram += other.vram;
    g->used += other.used;
  }
  return 0;
}

// gpu_index maps an open DRM node to its GPU, or returns -1.
static int gpu_index(int fd) {
  struct stat st;
  unsigned ours;
  if (fstat(fd, &st) || !S_ISCHR(st.st_mode))
    return -1;
  FILE *f = open_state("device-major");
  if (!f)
    return -1;
  int parsed = fscanf(f, "%u", &ours);
  fclose(f);
  if (parsed != 1 || major(st.st_rdev) != ours)
    return -1;
  unsigned minor = minor(st.st_rdev);
  if (minor >= FIRST_RENDER_MINOR)
    minor -= FIRST_RENDER_MINOR;
  return minor < MAX_GPUS ? (int)minor : -1;
}

API int amdgpu_device_initialize(int fd, uint32_t *major_version, uint32_t *minor_version,
                                 amdgpu_device_handle *handle) {
  if (!major_version || !minor_version || !handle)
    return -EINVAL;
  struct gpu g;
  int index = gpu_index(fd);
  int err = index < 0 ? -ENODEV : load(index, &g);
  if (err)
    return err;
  struct amdgpu_device *dev = malloc(sizeof(*dev));
  if (!dev)
    return -ENOMEM;
  dev->index = index;
  strcpy(dev->name, g.name);
  // amdgpu has been DRM driver version 3 since 2015. Minor 0 claims none of
  // the features later minors added.
  *major_version = 3;
  *minor_version = 0;
  *handle = dev;
  return 0;
}

API int amdgpu_device_deinitialize(amdgpu_device_handle dev) {
  if (!dev)
    return -EINVAL;
  free(dev);
  return 0;
}

API const char *amdgpu_get_marketing_name(amdgpu_device_handle dev) {
  return dev ? dev->name : NULL;
}

API int amdgpu_query_gpu_info(amdgpu_device_handle dev, struct amdgpu_gpu_info *info) {
  struct gpu g;
  if (!dev || !info)
    return -EINVAL;
  int err = load(dev->index, &g);
  if (err)
    return err;
  *info = (struct amdgpu_gpu_info){.asic_id = g.device_id, .cu_active_number = g.compute_units};
  return 0;
}

API int amdgpu_query_firmware_version(amdgpu_device_handle dev, unsigned type, unsigned instance, unsigned index,
                                      uint32_t *version, uint32_t *feature) {
  (void)type, (void)instance, (void)index;
  return dev && version && feature ? -EOPNOTSUPP : -EINVAL;
}

// All VRAM is CPU visible, nothing is pinned, and there is no GTT.
API int amdgpu_query_info(amdgpu_device_handle dev, unsigned id, unsigned size, void *value) {
  if (!dev || !value || !size)
    return -EINVAL;
  struct gpu g;
  int err = load(dev->index, &g);
  if (err)
    return err;

  union {
    struct drm_amdgpu_info_vram_gtt vram_gtt;
    struct drm_amdgpu_memory_info memory;
  } reply = {0};
  size_t full;
  switch (id) {
  case AMDGPU_INFO_VRAM_GTT:
    full = sizeof(reply.vram_gtt);
    reply.vram_gtt.vram_size = reply.vram_gtt.vram_cpu_accessible_size = g.vram;
    break;
  case AMDGPU_INFO_MEMORY:
    full = sizeof(reply.memory);
    reply.memory.vram = (struct drm_amdgpu_heap_info){
        .total_heap_size = g.vram,
        .usable_heap_size = g.vram,
        .heap_usage = g.used,
        .max_allocation = g.vram / 4 * 3, // amdgpu_kms.c: three quarters of the usable heap
    };
    reply.memory.cpu_accessible_vram = reply.memory.vram;
    break;
  default:
    return -EOPNOTSUPP;
  }
  memcpy(value, &reply, size < full ? size : full);
  return 0;
}
