// driver-probe RENDER_NODE COMPUTE_UNITS VRAM_BYTES NAME
//
// Opens a mock render node and checks everything the CUSE backend and its
// libdrm_amdgpu promise about it. Prints each mismatch and exits 1 if any.
#include <amdgpu.h>
#include <amdgpu_drm.h>

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <unistd.h>

static int failures;

static void equal(const char *what, long long got, long long want) {
  if (got != want) {
    printf("FAIL: %s = %lld, want %lld\n", what, got, want);
    failures++;
  }
}

// refused checks that a system call failed with the given errno.
static void refused(const char *what, long result, int want) {
  equal(what, result == -1 ? errno : 0, want);
}

static void check_file(int fd) {
  char byte = 0;
  refused("read errno", read(fd, &byte, 1), EOPNOTSUPP);
  refused("write errno", write(fd, &byte, 1), EOPNOTSUPP);
  refused("ioctl errno", ioctl(fd, _IOWR('d', 0, char[64]), NULL), ENOTTY);
}

static void check_memory(amdgpu_device_handle dev, uint64_t vram) {
  struct drm_amdgpu_info_vram_gtt size;
  equal("VRAM_GTT query", amdgpu_query_info(dev, AMDGPU_INFO_VRAM_GTT, sizeof(size), &size), 0);
  equal("vram_size", size.vram_size, vram);
  // The profile's own numbers are not known here: CPU visible VRAM is some of
  // the VRAM, and there is GTT, as on real amdgpu.
  equal("vram_cpu_accessible_size within VRAM", size.vram_cpu_accessible_size > 0 && size.vram_cpu_accessible_size <= vram, 1);
  equal("gtt_size present", size.gtt_size > 0, 1);

  struct drm_amdgpu_memory_info memory;
  equal("MEMORY query", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, sizeof(memory), &memory), 0);
  equal("total_heap_size", memory.vram.total_heap_size, vram);
  equal("usable_heap_size", memory.vram.usable_heap_size, vram);
  equal("heap_usage within VRAM", memory.vram.heap_usage <= vram, 1);
  equal("max_allocation", memory.vram.max_allocation, vram / 4 * 3);
  equal("cpu_accessible_vram total", memory.cpu_accessible_vram.total_heap_size, size.vram_cpu_accessible_size);
  equal("gtt total", memory.gtt.total_heap_size, size.gtt_size);
  equal("gtt max_allocation", memory.gtt.max_allocation, size.gtt_size / 4 * 3);

  // HAMi asks for the first heap only.
  struct {
    struct drm_amdgpu_heap_info heap;
    uint64_t guard;
  } prefix = {.guard = 0x5a5a};
  equal("short MEMORY query", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, sizeof(prefix.heap), &prefix.heap), 0);
  equal("short total_heap_size", prefix.heap.total_heap_size, vram);
  equal("bytes after a short buffer", prefix.guard, 0x5a5a);

  unsigned char oversized[sizeof memory + 1] = {[sizeof memory] = 0x5a};
  equal("oversized MEMORY query", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, sizeof oversized, oversized), 0);
  struct drm_amdgpu_memory_info decoded;
  memcpy(&decoded, oversized, sizeof decoded);
  equal("oversized total_heap_size", decoded.vram.total_heap_size, vram);
  equal("bytes after the reply", oversized[sizeof memory], 0x5a);
}

static void check_refusals(int fd, amdgpu_device_handle dev) {
  uint32_t major, minor, version, feature;
  char buffer[sizeof(struct drm_amdgpu_memory_info) + 1];
  amdgpu_device_handle other;
  equal("empty buffer", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, 0, buffer), -EINVAL);
  equal("no buffer", amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, 8, NULL), -EINVAL);
  equal("unknown query", amdgpu_query_info(dev, AMDGPU_INFO_TIMESTAMP, 8, buffer), -EINVAL);
  equal("firmware query", amdgpu_query_firmware_version(dev, 0, 0, 0, &version, &feature), -EOPNOTSUPP);
  equal("query without a device", amdgpu_query_info(NULL, AMDGPU_INFO_MEMORY, 8, buffer), -EINVAL);
  equal("GPU info without a device", amdgpu_query_gpu_info(NULL, NULL), -EINVAL);
  equal("release without a device", amdgpu_device_deinitialize(NULL), -EINVAL);
  equal("initialize without a handle", amdgpu_device_initialize(fd, &major, &minor, NULL), -EINVAL);

  int null = open("/dev/null", O_RDWR);
  equal("initialize on /dev/null", amdgpu_device_initialize(null, &major, &minor, &other), -ENODEV);
  close(null);
  equal("initialize on a closed file", amdgpu_device_initialize(null, &major, &minor, &other), -ENODEV);
}

int main(int argc, char **argv) {
  int hold = argc == 3 && strcmp(argv[2], "--hold") == 0;
  if (!hold && argc != 5) {
    fprintf(stderr, "usage: %s RENDER_NODE {COMPUTE_UNITS VRAM_BYTES NAME | --hold}\n", argv[0]);
    return 2;
  }
  int fd = open(argv[1], O_RDWR | O_CLOEXEC);
  if (fd < 0) {
    printf("FAIL: open %s: %s\n", argv[1], strerror(errno));
    return 1;
  }
  uint32_t major, minor;
  amdgpu_device_handle dev;
  int err = amdgpu_device_initialize(fd, &major, &minor, &dev);
  if (err) {
    printf("FAIL: initialize %s: %s\n", argv[1], strerror(-err));
    return 1;
  }
  if (hold) {
    char line[16];
    puts("ready");
    fflush(stdout);
    while (fgets(line, sizeof line, stdin)) {
      struct amdgpu_gpu_info gpu;
      struct drm_amdgpu_memory_info memory;
      printf("%d %d\n", amdgpu_query_gpu_info(dev, &gpu), amdgpu_query_info(dev, AMDGPU_INFO_MEMORY, sizeof memory, &memory));
      fflush(stdout);
    }
    amdgpu_device_deinitialize(dev);
    close(fd);
    return 0;
  }

  check_file(fd);
  equal("DRM major version", major, 3);

  struct amdgpu_gpu_info gpu;
  equal("GPU info query", amdgpu_query_gpu_info(dev, &gpu), 0);
  equal("cu_active_number", gpu.cu_active_number, atoll(argv[2]));
  equal("device ID present", gpu.asic_id != 0, 1);
  equal("family_id", gpu.family_id, AMDGPU_FAMILY_AI);
  equal("vram_bit_width present", gpu.vram_bit_width > 0, 1);
  equal("max_engine_clk present", gpu.max_engine_clk > 0, 1);
  equal("max_memory_clk present", gpu.max_memory_clk > 0, 1);
  equal("vram_type", gpu.vram_type, AMDGPU_VRAM_TYPE_HBM);
  const char *name = amdgpu_get_marketing_name(dev);
  if (!name || strcmp(name, argv[4])) {
    printf("FAIL: marketing name = %s, want %s\n", name ? name : "(none)", argv[4]);
    failures++;
  }
  check_memory(dev, strtoull(argv[3], NULL, 10));
  check_refusals(fd, dev);

  equal("release", amdgpu_device_deinitialize(dev), 0);
  close(fd);
  if (!failures)
    printf("%s: %s, %s compute units, %s bytes\n", argv[1], argv[4], argv[2], argv[3]);
  return failures ? 1 : 0;
}
