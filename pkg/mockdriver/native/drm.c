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
#include <strings.h>
#include <sys/stat.h>
#include <sys/sysmacros.h>

#define API __attribute__((visibility("default")))

enum { MAX_GPUS = 64, FIRST_RENDER_MINOR = 128 };

struct amdgpu_device {
  int index;
  char name[256];
};

struct gpu {
  char name[256];
  uint32_t device_id, compute_units; // of the whole card, see load
  uint32_t gfx_target, gfx_max_mhz, mem_max_mhz, vram_type, vram_bit_width;
  uint64_t counter_khz;
  uint64_t vram, used;          // bytes
  uint64_t visible, gtt;        // bytes, visible is of the whole card
};

static FILE *open_state(const char *file) {
  const char *root = getenv("FAKE_GPU_STATE_DIR");
  char path[PATH_MAX];
  int n = snprintf(path, sizeof(path), "%s/%s", root && *root ? root : "/var/lib/fake-gpu", file);
  return n < (int)sizeof(path) ? fopen(path, "re") : NULL;
}

static uint32_t vram_type(const char *name) {
  // Profiles write the type as HBM3E or GDDR6.
  if (!strncasecmp(name, "hbm", 3))
    return AMDGPU_VRAM_TYPE_HBM;
  return !strcasecmp(name, "gddr6") ? AMDGPU_VRAM_TYPE_GDDR6 : AMDGPU_VRAM_TYPE_UNKNOWN;
}

// card_used sums the VRAM in use over the partitions at one address: the real
// driver answers every partition node from the VRAM manager of the whole card.
// A snapshot that is absent or unreadable counts for nothing.
static unsigned long long card_used(const char *bdf) {
  unsigned long long sum = 0;
  for (int i = 0; i < MAX_GPUS; i++) {
    char file[32], row[4][256];
    snprintf(file, sizeof(file), "smi/gpu%d", i);
    FILE *f = open_state(file);
    if (!f)
      continue;
    int rows = 0;
    while (rows < 4 && fgets(row[rows], sizeof(row[0]), f))
      rows++;
    fclose(f);
    unsigned long long used;
    row[3][strcspn(row[3], "\n")] = 0;
    if (rows == 4 && !strcmp(row[3], bdf) && sscanf(row[0], "%*d %*d %*d %*d %llu", &used) == 1 && used <= UINT64_MAX >> 20)
      sum += used;
  }
  return sum;
}

// load fills g, or fails with ENODEV for a GPU that is absent or has a fatal
// fault, and EIO for a snapshot it cannot parse. It accepts what the AMD SMI
// mock accepts: four rows at least, and an empty or missing status row.
static int load(int index, struct gpu *g) {
  char file[32], row[5][256], line[256], status[32] = "", type[16] = "";
  snprintf(file, sizeof(file), "smi/gpu%d", index);
  FILE *f = open_state(file);
  if (!f)
    return -ENODEV;
  *g = (struct gpu){0};
  // The rows hold this partition. Like the real driver, libdrm answers with
  // the whole card on every partition node, which the key lines give.
  unsigned long long card_vram = 0, card_cus = 0, visible = 0, gtt = 0;
  unsigned render, target = 0;
  unsigned long long counter = 0;
  unsigned bit_width = 0;
  int rows = 0;
  for (; fgets(line, sizeof(line), f); rows++) {
    if (rows < 5)
      memcpy(row[rows], line, sizeof(line));
    else {
      if (rows == 5)
        sscanf(line, "%u %u %u %u %u %u", &g->device_id, &g->compute_units, &target, &render, &g->gfx_max_mhz,
               &g->mem_max_mhz);
      sscanf(line, "card_cus %llu", &card_cus);
      sscanf(line, "card_vram %llu", &card_vram);
      sscanf(line, "visible_vram %llu", &visible);
      sscanf(line, "gtt %llu", &gtt);
      sscanf(line, "vram_type %15s", type);
      sscanf(line, "vram_bit_width %u", &bit_width);
      sscanf(line, "gpu_counter_freq %llu", &counter);
    }
  }
  fclose(f);
  g->gfx_target = target;

  unsigned long long used, total, uncorrectable;
  if (rows < 4 || sscanf(row[0], "%*d %*d %*d %*d %llu %llu %llu", &used, &total, &uncorrectable) != 3 ||
      total > UINT64_MAX >> 20 || used > total)
    return -EIO;
  if (rows > 4)
    sscanf(row[4], "%31s", status);
  // The same rule as ras/fatal_error in the agent's sysfs tree.
  if (!strcmp(status, "crashed") || uncorrectable)
    return -ENODEV;
  row[1][strcspn(row[1], "\n")] = 0;
  strcpy(g->name, row[1]);
  if (card_cus && card_cus <= UINT32_MAX)
    g->compute_units = (uint32_t)card_cus;
  unsigned long long slice_vram = total;
  if (card_vram > total && card_vram <= UINT64_MAX >> 20)
    total = card_vram;
  g->vram = (uint64_t)total << 20;
  g->used = (uint64_t)used << 20;
  if (card_vram > slice_vram) {
    row[3][strcspn(row[3], "\n")] = 0;
    unsigned long long all = card_used(row[3]);
    if (all > used && all <= UINT64_MAX >> 20)
      g->used = (uint64_t)all << 20;
  }
  // The snapshot gives the visible VRAM of the slice. A snapshot without it
  // says nothing against a large BAR, which every profile card has.
  g->visible = g->vram;
  if (visible && slice_vram)
    g->visible = (uint64_t)((unsigned __int128)visible * total / slice_vram);
  if (g->visible > g->vram)
    g->visible = g->vram;
  g->gtt = gtt;
  g->vram_type = vram_type(type);
  g->vram_bit_width = bit_width;
  g->counter_khz = counter;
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
  // Left zero, for want of a source in the snapshot: chip_rev and the shader
  // engine and register fields. vram_bit_width and gpu_counter_freq are zero
  // for a profile that does not state them.
  *info = (struct amdgpu_gpu_info){.asic_id = g.device_id,
                                   .family_id = g.gfx_target / 10000 == 9 ? AMDGPU_FAMILY_AI : AMDGPU_FAMILY_UNKNOWN,
                                   .max_engine_clk = (uint64_t)g.gfx_max_mhz * 1000, // kHz
                                   .max_memory_clk = (uint64_t)g.mem_max_mhz * 1000,
                                   .cu_active_number = g.compute_units,
                                   .vram_type = g.vram_type,
                                   .vram_bit_width = g.vram_bit_width,
                                   .gpu_counter_freq = g.counter_khz};
  return 0;
}

API int amdgpu_query_firmware_version(amdgpu_device_handle dev, unsigned type, unsigned instance, unsigned index,
                                      uint32_t *version, uint32_t *feature) {
  (void)type, (void)instance, (void)index;
  return dev && version && feature ? -EOPNOTSUPP : -EINVAL;
}

static struct drm_amdgpu_heap_info heap(uint64_t size, uint64_t used) {
  return (struct drm_amdgpu_heap_info){
      .total_heap_size = size,
      .usable_heap_size = size,
      .heap_usage = used < size ? used : size,
      .max_allocation = size / 4 * 3, // amdgpu_kms.c: three quarters of the usable heap
  };
}

// Nothing is pinned, so GTT is never in use. Like the kernel, an id this does
// not answer is EINVAL.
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
    reply.vram_gtt.vram_size = g.vram;
    reply.vram_gtt.vram_cpu_accessible_size = g.visible;
    reply.vram_gtt.gtt_size = g.gtt;
    break;
  case AMDGPU_INFO_MEMORY:
    full = sizeof(reply.memory);
    reply.memory.vram = heap(g.vram, g.used);
    reply.memory.cpu_accessible_vram = heap(g.visible, g.used);
    reply.memory.gtt = heap(g.gtt, 0);
    break;
  default:
    return -EINVAL;
  }
  memcpy(value, &reply, size < full ? size : full);
  return 0;
}
