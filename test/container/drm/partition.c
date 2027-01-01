// A partition node reports the whole card through libdrm, as the real driver
// does, and an older snapshot without the card rows still loads.
//
// /dev/null stands in for the render node: the library names a GPU by the
// major and minor of the device, and gpu3 is minor 3 of major 1.
#include <amdgpu.h>
#include <amdgpu_drm.h>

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

  snprintf(whole, sizeof whole, "rm -rf %s", dir);
  if (system(whole))
    failures++;
  puts(failures ? "FAIL" : "ok");
  return failures != 0;
}
