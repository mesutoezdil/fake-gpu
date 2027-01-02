// A partition node reports the whole card through libdrm, as the real driver
// does, and an older snapshot without the card rows still loads.
//
// /dev/null stands in for the render node: the library names a GPU by the
// major and minor of the device, and gpu3 is minor 3 of major 1.
#include <amdgpu.h>
#include <amdgpu_drm.h>

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

static int failures;

static void equal(const char *what, unsigned long long got, unsigned long long want) {
  if (got != want) {
    printf("FAIL: %s = %llu, want %llu\n", what, got, want);
    failures++;
  }
}

static void write_file(const char *dir, const char *name, const char *text) {
  char path[512];
  snprintf(path, sizeof path, "%s/%s", dir, name);
  FILE *f = fopen(path, "w");
  if (!f || fputs(text, f) == EOF || fclose(f)) {
    perror(path);
    exit(2);
  }
}

static void check(const char *dir, const char *what, const char *snapshot, unsigned long long cus, unsigned long long vram) {
  write_file(dir, "smi/gpu3", snapshot);
  int fd = open("/dev/null", O_RDWR);
  uint32_t major, minor;
  amdgpu_device_handle dev;
  int err = amdgpu_device_initialize(fd, &major, &minor, &dev);
  if (err) {
    printf("FAIL: %s: initialize: %d\n", what, err);
    failures++;
    return;
  }
  struct amdgpu_gpu_info gpu;
  struct drm_amdgpu_info_vram_gtt size;
  struct drm_amdgpu_memory_info memory;
  equal("gpu info query", amdgpu_query_gpu_info(dev, &gpu), 0);
  equal("vram_gtt query", amdgpu_query_info(dev, AMDGPU_INFO_VRAM_GTT, sizeof size, &size), 0);
  equal("memory query", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, sizeof memory, &memory), 0);
  printf("%s: %u compute units, %llu bytes\n", what, gpu.cu_active_number, (unsigned long long)size.vram_size);
  equal("cu_active_number", gpu.cu_active_number, cus);
  equal("vram_size", size.vram_size, vram);
  equal("total_heap_size", memory.vram.total_heap_size, vram);
  equal("max_allocation", memory.vram.max_allocation, vram / 4 * 3);
  amdgpu_device_deinitialize(dev);
  close(fd);
}

// detail checks what the snapshot says about memory types and clocks, and the
// snapshots that used to fail: a status row left empty, and no rows past the BDF.
static void detail(const char *dir) {
  static const char half[] = "40 100 750 5 300 98304 0 500 1300\nAMD Instinct MI300X\nU\n0000:05:00.0\nhealthy 0 0\n"
                             "29857 152 90402 131 2100 1300\nslice 1\ncard_cus 304\ncard_vram 196608\ncompute DPX\n"
                             "visible_vram 51539607552\ngtt 274877906944\nvram_type HBM3E\nvram_bit_width 8192\ngpu_counter_freq 100000\n";
  write_file(dir, "smi/gpu3", half);
  int fd = open("/dev/null", O_RDWR);
  uint32_t major, minor;
  amdgpu_device_handle dev;
  if (amdgpu_device_initialize(fd, &major, &minor, &dev)) {
    puts("FAIL: detail: initialize");
    failures++;
    return;
  }
  struct amdgpu_gpu_info gpu;
  struct drm_amdgpu_info_vram_gtt size;
  struct drm_amdgpu_memory_info memory;
  equal("detail gpu info", amdgpu_query_gpu_info(dev, &gpu), 0);
  equal("detail vram_gtt", amdgpu_query_info(dev, AMDGPU_INFO_VRAM_GTT, sizeof size, &size), 0);
  equal("detail memory", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, sizeof memory, &memory), 0);
  equal("family_id", gpu.family_id, AMDGPU_FAMILY_AI);
  equal("vram_bit_width", gpu.vram_bit_width, 8192);
  equal("gpu_counter_freq", gpu.gpu_counter_freq, 100000);
  equal("max_engine_clk", gpu.max_engine_clk, 2100000);
  equal("max_memory_clk", gpu.max_memory_clk, 1300000);
  equal("vram_type", gpu.vram_type, AMDGPU_VRAM_TYPE_HBM);
  equal("vram_cpu_accessible_size", size.vram_cpu_accessible_size, 2 * 51539607552ULL); // the whole card
  equal("gtt_size", size.gtt_size, 274877906944ULL);
  equal("cpu accessible total", memory.cpu_accessible_vram.total_heap_size, 2 * 51539607552ULL);
  equal("gtt total", memory.gtt.total_heap_size, 274877906944ULL);
  equal("gtt max_allocation", memory.gtt.max_allocation, 274877906944ULL / 4 * 3);
  equal("gtt usage", memory.gtt.heap_usage, 0);
  equal("unknown query", amdgpu_query_info(dev, AMDGPU_INFO_TIMESTAMP, 8, &size), -EINVAL);
  amdgpu_device_deinitialize(dev);
  close(fd);

  static const char *const sparse[] = {"40 100 750 5 300 98304 0 500 1300\nAMD Instinct MI300X\nU\n0000:05:00.0\n\n",
                                       "40 100 750 5 300 98304 0 500 1300\nAMD Instinct MI300X\nU\n0000:05:00.0\n"};
  for (size_t i = 0; i < sizeof sparse / sizeof *sparse; i++) {
    write_file(dir, "smi/gpu3", sparse[i]);
    fd = open("/dev/null", O_RDWR);
    equal("sparse snapshot initialize", amdgpu_device_initialize(fd, &major, &minor, &dev), 0);
    equal("sparse snapshot gpu info", amdgpu_query_gpu_info(dev, &gpu), 0);
    equal("sparse snapshot memory", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, sizeof memory, &memory), 0);
    equal("sparse total_heap_size", memory.vram.total_heap_size, 96ULL << 30);
    equal("sparse vram_bit_width", gpu.vram_bit_width, 0);
    equal("sparse gpu_counter_freq", gpu.gpu_counter_freq, 0);
    equal("sparse visible heap", memory.cpu_accessible_vram.total_heap_size, 96ULL << 30);
    amdgpu_device_deinitialize(dev);
    close(fd);
  }
}

// used checks that a partition node reports the VRAM in use of the whole card,
// and that a card of its own or another address is not added to it.
static void used(const char *dir) {
  static const char tail[] = "29857 152 90402 131 2100 1300\nslice 0\ncard_cus 304\ncard_vram 196608\ncompute DPX\n";
  char text[512];
  // gpu2 is busy with 100 MiB, gpu3 is its idle half, gpu1 is another card.
  snprintf(text, sizeof text, "40 100 750 5 100 98304 0 500 1300\nAMD Instinct MI300X\nU\n0000:05:00.0\nhealthy 0 0\n%s", tail);
  write_file(dir, "smi/gpu2", text);
  snprintf(text, sizeof text, "40 100 750 5 0 98304 0 500 1300\nAMD Instinct MI300X\nU\n0000:05:00.0\nhealthy 0 0\n%s", tail);
  write_file(dir, "smi/gpu3", text);
  snprintf(text, sizeof text, "40 100 750 5 7 98304 0 500 1300\nAMD Instinct MI300X\nU\n0000:06:00.0\nhealthy 0 0\n%s", tail);
  write_file(dir, "smi/gpu1", text);
  int fd = open("/dev/null", O_RDWR);
  uint32_t major, minor;
  amdgpu_device_handle dev;
  struct drm_amdgpu_memory_info memory;
  equal("used: initialize", amdgpu_device_initialize(fd, &major, &minor, &dev), 0);
  equal("used: memory", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, sizeof memory, &memory), 0);
  equal("idle half vram usage", memory.vram.heap_usage, 100ULL << 20);
  equal("idle half visible usage", memory.cpu_accessible_vram.heap_usage, 100ULL << 20);
  equal("idle half gtt usage", memory.gtt.heap_usage, 0);
  amdgpu_device_deinitialize(dev);
  close(fd);
}

int main(void) {
  char dir[] = "./drm-partition.XXXXXX";
  if (!mkdtemp(dir)) {
    perror("mkdtemp");
    return 2;
  }
  char smi[512];
  snprintf(smi, sizeof smi, "%s/smi", dir);
  if (mkdir(smi, 0700)) {
    perror("mkdir");
    return 2;
  }
  setenv("FAKE_GPU_STATE_DIR", dir, 1);
  write_file(dir, "device-major", "1\n");

  static const char half[] = "40 100 750 5 300 98304 0 500 1300\nAMD Instinct MI300X\nU\n0000:05:00.0\nhealthy 0 0\n"
                             "29857 152 90402 131 2100 1300\nslice 1\n";
  char whole[512];
  snprintf(whole, sizeof whole, "%scard_cus 304\ncard_vram 196608\ncompute DPX\n", half);
  check(dir, "DPX partition", whole, 304, 192ULL << 30);
  check(dir, "snapshot without the card rows", half, 152, 96ULL << 30);

  snprintf(whole, sizeof whole, "%scard_cus 304\ncard_vram 196608\ncompute SPX\n", "40 100 750 5 300 196608 0 500 1300\nAMD Instinct MI300X\nU\n0000:05:00.0\nhealthy 0 0\n29857 304 90402 131 2100 1300\n");
  check(dir, "SPX card", whole, 304, 192ULL << 30);

  detail(dir);
  used(dir);

  snprintf(whole, sizeof whole, "rm -rf %s", dir);
  if (system(whole))
    failures++;
  puts(failures ? "FAIL" : "ok");
  return failures != 0;
}
