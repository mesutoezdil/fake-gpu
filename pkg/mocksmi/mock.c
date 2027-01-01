// libamd_smi for GPUs that exist only as files. The node agent keeps one
// snapshot per GPU in the state directory (format: pkg/smistate) and replaces
// it by rename, so every call here reads its GPU again and keeps no copy. The
// only state in the library is how many callers have initialized it.
//
// A field the snapshot has no value for is all ones, AMD's "not available";
// zero would reach the exporter as a measurement.
#include "amdsmi.h"

#include <ctype.h>
#include <errno.h>
#include <inttypes.h>
#include <limits.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <time.h>

enum { MAX_GPUS = 64, UW_PER_W = 1000000, PAGE = 4096, FIRST_BAD_PAGE = 0x1000, MAX_BAD_PAGES = 1024 };
#define SOCKET ((amdsmi_socket_handle)0xA000)
#define FIRST_GPU 0x1000u

static atomic_int users;

bool mock_initialized(void) { return atomic_load(&users) > 0; }

// ---- snapshots ----

struct gpu {
  unsigned index;
  unsigned temp, power, cap, util, used, total, gfx, mem; // C, W, W, %, MiB, MiB, MHz, MHz
  uint64_t ecc;
  char name[128], uuid[64], status[32];
  amdsmi_bdf_t bdf;
  unsigned throttled, pages;
  unsigned device, cus, target, render, gfx_max, mem_max;
  unsigned slice, gfx_min, mem_min, sub_vendor, sub_device;
  unsigned pcie_gen, pcie_max_gen, pcie_width, pcie_max_width;
  unsigned card_xcc; // XCCs of the whole card
  char compute[16], memory[16], vram_type[16], driver[128], serial[17], hive[32];
  unsigned long long visible, gtt; // bytes
};

static FILE *open_state(const char *name) {
  const char *dir = getenv("FAKE_GPU_STATE_DIR");
  char path[4096];
  snprintf(path, sizeof path, "%s/smi/%s", dir && *dir ? dir : "/var/lib/fake-gpu", name);
  return fopen(path, "re");
}

// gpu_count is -1 while the agent has not written its state yet.
static int gpu_count(void) {
  FILE *f = open_state("count");
  int n = -1;
  if (!f) return -1;
  if (fscanf(f, "%d", &n) != 1 || n < 0 || n > MAX_GPUS) n = -1;
  fclose(f);
  return n;
}

static bool decimal(const char **text, uint64_t max, uint64_t *value) {
  const char *start = *text + strspn(*text, " \t");
  if (!isdigit((unsigned char)*start)) return false;
  char *end;
  errno = 0;
  uintmax_t v = strtoumax(start, &end, 10);
  if (errno || v > max || (*end && !isspace((unsigned char)*end))) return false;
  *text = end;
  *value = (uint64_t)v;
  return true;
}

// signed_decimal reads a counter the agent wrote with %d. A negative reading is
// no measurement, so it is clamped to zero instead of failing the snapshot.
static bool signed_decimal(const char **text, uint64_t max, uint64_t *value) {
  const char *start = *text + strspn(*text, " \t");
  if (*start != '-') return decimal(text, max, value);
  *text = start + 1;
  if (!decimal(text, UINT64_MAX, value)) return false;
  *value = 0;
  return true;
}

static bool parse_counters(struct gpu *g, const char *line) {
  unsigned *fields[] = {&g->temp, &g->power, &g->cap, &g->util, &g->used, &g->total, NULL, &g->gfx, &g->mem};
  for (size_t i = 0; i < sizeof fields / sizeof *fields; i++) {
    uint64_t value;
    if (!signed_decimal(&line, fields[i] ? UINT_MAX : UINT64_MAX, &value)) return false;
    if (fields[i]) *fields[i] = (unsigned)value;
    else g->ecc = value;
  }
  return !line[strspn(line, " \t\r")];
}

static bool parse_line(struct gpu *g, int row, const char *line) {
  unsigned domain, bus, dev, fn;
  switch (row) {
  case 0:
    return parse_counters(g, line);
  case 1: snprintf(g->name, sizeof g->name, "%s", line); break;
  case 2: snprintf(g->uuid, sizeof g->uuid, "%s", line); break;
  case 3:
    if (sscanf(line, "%x:%x:%x.%x", &domain, &bus, &dev, &fn) != 4 || fn > 7 || dev > 31 || bus > 255) return false;
    g->bdf = (amdsmi_bdf_t){.bdf = {fn, dev, bus, domain}};
    break;
  case 4: {
    if (!*line) break; // older snapshots end after the BDF
    int offset = 0;
    uint64_t throttled, pages;
    if (sscanf(line, "%31s%n", g->status, &offset) != 1 || !isspace((unsigned char)line[offset])) return false;
    line += offset;
    if (!decimal(&line, 1, &throttled) || !decimal(&line, UINT_MAX, &pages) || line[strspn(line, " \t\r")])
      return false;
    g->throttled = (unsigned)throttled;
    g->pages = (unsigned)pages;
    break;
  }
  case 5:
    sscanf(line, "%u %u %u %u %u %u", &g->device, &g->cus, &g->target, &g->render, &g->gfx_max, &g->mem_max);
    break;
  default: // "key value" lines; a key this library does not know is skipped
    (void)(sscanf(line, "slice %u", &g->slice) == 1 || sscanf(line, "compute %15s", g->compute) == 1 ||
           sscanf(line, "memory %15s", g->memory) == 1 || sscanf(line, "gfx_min %u", &g->gfx_min) == 1 ||
           sscanf(line, "card_xcc %u", &g->card_xcc) == 1 ||
           sscanf(line, "mem_min %u", &g->mem_min) == 1 ||
           sscanf(line, "pcie_gen %u", &g->pcie_gen) == 1 || sscanf(line, "pcie_max_gen %u", &g->pcie_max_gen) == 1 ||
           sscanf(line, "pcie_width %u", &g->pcie_width) == 1 ||
           sscanf(line, "pcie_max_width %u", &g->pcie_max_width) == 1 || sscanf(line, "visible_vram %llu", &g->visible) == 1 ||
           sscanf(line, "gtt %llu", &g->gtt) == 1 || sscanf(line, "vram_type %15s", g->vram_type) == 1 ||
           sscanf(line, "subsystem %x %x", &g->sub_vendor, &g->sub_device) == 2 ||
           sscanf(line, "unique_id %16s", g->serial) == 1 || sscanf(line, "driver %127s", g->driver) == 1 ||
           sscanf(line, "hive %31s", g->hive) == 1);
  }
  return true;
}

static amdsmi_status_t read_gpu(unsigned index, struct gpu *g) {
  char name[16], text[4096], *rest = text, *line;
  snprintf(name, sizeof name, "gpu%u", index);
  FILE *f = open_state(name);
  if (!f) return AMDSMI_STATUS_NOT_FOUND;
  size_t n = fread(text, 1, sizeof text - 1, f);
  bool truncated = n == sizeof text - 1 && fgetc(f) != EOF;
  fclose(f);
  if (truncated) return AMDSMI_STATUS_UNEXPECTED_DATA;
  text[n] = 0;

  *g = (struct gpu){.index = index, .render = 128 + index, .pcie_gen = 5, .pcie_max_gen = 5, .pcie_width = 16, .pcie_max_width = 16};
  int row = 0;
  for (; (line = strsep(&rest, "\n")); row++) {
    if (!parse_line(g, row, line)) return AMDSMI_STATUS_UNEXPECTED_DATA;
  }
  return row >= 4 ? AMDSMI_STATUS_SUCCESS : AMDSMI_STATUS_UNEXPECTED_DATA;
}

// query is the start of every per-GPU call: it checks the library state, the
// handle and the caller's output pointer, then reads the snapshot.
static amdsmi_status_t query(amdsmi_processor_handle handle, const void *out, struct gpu *g) {
  if (!mock_initialized()) return AMDSMI_STATUS_NOT_INIT;
  uintptr_t index = (uintptr_t)handle - FIRST_GPU;
  if (!out || index >= MAX_GPUS || (int)index >= gpu_count()) return AMDSMI_STATUS_INVAL;
  return read_gpu(index, g);
}

#define QUERY(handle, out)                                                                                            \
  struct gpu g;                                                                                                       \
  amdsmi_status_t status = query(handle, out, &g);                                                                    \
  if (status != AMDSMI_STATUS_SUCCESS) return status

// ---- derived values ----

static const struct {
  const char *name;
  amdsmi_accelerator_partition_type_t type;
  unsigned slices;
} modes[] = {{"SPX", AMDSMI_ACCELERATOR_PARTITION_SPX, 1},
             {"DPX", AMDSMI_ACCELERATOR_PARTITION_DPX, 2},
             {"TPX", AMDSMI_ACCELERATOR_PARTITION_TPX, 3},
             {"QPX", AMDSMI_ACCELERATOR_PARTITION_QPX, 4},
             {"CPX", AMDSMI_ACCELERATOR_PARTITION_CPX, 8}};

// mode_of returns an index into modes, or -1 when the snapshot names none.
static int mode_of(const struct gpu *g) {
  for (int i = 0; i < (int)(sizeof modes / sizeof *modes); i++)
    if (!strcmp(g->compute, modes[i].name)) return i;
  return -1;
}

// card_of numbers physical cards: the slices of one share serial and OAM.
static unsigned card_of(const struct gpu *g) {
  int mode = mode_of(g);
  return g->index / (mode < 0 ? 1 : modes[mode].slices);
}

// Junction and memory run 6 C above and 4 C below edge, as in the hwmon files
// of pkg/sysfs. A crashed GPU reads 0 everywhere.
static unsigned junction(const struct gpu *g) { return g->temp ? g->temp + 6 : 0; }
static unsigned hbm(const struct gpu *g) { return g->temp > 4 ? g->temp - 4 : 0; }

static bool links_down(const struct gpu *g) {
  return !strcmp(g->status, "xgmi_link_down") || !strcmp(g->status, "crashed");
}

// fill_links gives every other card of the hive one slot, up while both ends are. A
// snapshot without a hive line is in none, so it has no peers. Slices
// of a card share its links, so a peer card counts once, and is down if any of
// its slices is. Slots without a card stay "not available", AMD's disabled.
static void fill_links(const struct gpu *self, uint16_t link[AMDSMI_MAX_NUM_XGMI_LINKS]) {
  uint64_t card[AMDSMI_MAX_NUM_XGMI_LINKS];
  int cards = 0, count = gpu_count();
  for (int i = 0; i < count; i++) {
    struct gpu peer;
    if (read_gpu(i, &peer) != AMDSMI_STATUS_SUCCESS || peer.bdf.as_uint == self->bdf.as_uint ||
        !*self->hive || strcmp(peer.hive, self->hive))
      continue;
    int slot = 0;
    while (slot < cards && card[slot] != peer.bdf.as_uint) slot++;
    if (slot == AMDSMI_MAX_NUM_XGMI_LINKS) continue;
    if (slot == cards) {
      card[cards++] = peer.bdf.as_uint;
      link[slot] = !links_down(self);
    }
    if (links_down(&peer)) link[slot] = 0;
  }
}

// ---- library ----

amdsmi_status_t amdsmi_init(uint64_t flags) {
  if (!(flags & AMDSMI_INIT_AMD_GPUS)) return AMDSMI_STATUS_INVAL;
  if (gpu_count() < 0) return AMDSMI_STATUS_NOT_FOUND;
  if (atomic_fetch_add(&users, 1) == 0) fputs("fake-gpu: AMD SMI ABI 27 backend initialized\n", stderr);
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_shut_down(void) {
  int n = atomic_load(&users);
  while (n > 0 && !atomic_compare_exchange_weak(&users, &n, n - 1)) {
  }
  return n > 0 ? AMDSMI_STATUS_SUCCESS : AMDSMI_STATUS_NOT_INIT;
}

amdsmi_status_t amdsmi_get_lib_version(amdsmi_version_t *version) {
  if (!version) return AMDSMI_STATUS_INVAL;
  *version = (amdsmi_version_t){.major = 27, .minor = 2, .build = "27.2.0 (fake-gpu)"};
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_status_code_to_string(amdsmi_status_t status, const char **text) {
  if (!text) return AMDSMI_STATUS_INVAL;
#define STATUS(code) case AMDSMI_STATUS_##code: *text = "AMDSMI_STATUS_" #code; return AMDSMI_STATUS_SUCCESS
  switch (status) {
  STATUS(SUCCESS);
  STATUS(INVAL);
  STATUS(NOT_SUPPORTED);
  STATUS(NOT_YET_IMPLEMENTED);
  STATUS(FAIL_LOAD_MODULE);
  STATUS(FAIL_LOAD_SYMBOL);
  STATUS(DRM_ERROR);
  STATUS(API_FAILED);
  STATUS(TIMEOUT);
  STATUS(RETRY);
  STATUS(NO_PERM);
  STATUS(INTERRUPT);
  STATUS(IO);
  STATUS(ADDRESS_FAULT);
  STATUS(FILE_ERROR);
  STATUS(OUT_OF_RESOURCES);
  STATUS(INTERNAL_EXCEPTION);
  STATUS(INPUT_OUT_OF_BOUNDS);
  STATUS(INIT_ERROR);
  STATUS(REFCOUNT_OVERFLOW);
  STATUS(DIRECTORY_NOT_FOUND);
  STATUS(IPC_ERROR);
  STATUS(BUSY);
  STATUS(NOT_FOUND);
  STATUS(NOT_INIT);
  STATUS(NO_SLOT);
  STATUS(DRIVER_NOT_LOADED);
  STATUS(MORE_DATA);
  STATUS(NO_DATA);
  STATUS(INSUFFICIENT_SIZE);
  STATUS(UNEXPECTED_SIZE);
  STATUS(UNEXPECTED_DATA);
  STATUS(NON_AMD_CPU);
  STATUS(NO_ENERGY_DRV);
  STATUS(NO_MSR_DRV);
  STATUS(NO_HSMP_DRV);
  STATUS(NO_HSMP_SUP);
  STATUS(NO_HSMP_MSG_SUP);
  STATUS(HSMP_TIMEOUT);
  STATUS(NO_DRV);
  STATUS(FILE_NOT_FOUND);
  STATUS(ARG_PTR_NULL);
  STATUS(AMDGPU_RESTART_ERR);
  STATUS(SETTING_UNAVAILABLE);
  STATUS(CORRUPTED_EEPROM);
  STATUS(MAP_ERROR);
  STATUS(UNKNOWN_ERROR);
  default:
    *text = "Unrecognized AMD SMI status";
    return AMDSMI_STATUS_UNKNOWN_ERROR;
  }
#undef STATUS
}

// Not in the pinned header, but AMD's Python binding looks it up on import.
// Nothing here ever hands out such a list.
void amdsmi_free_name_value_pairs(void *pairs) { (void)pairs; }

// ---- enumeration ----

// list answers the two-step protocol of the handle calls: a NULL array asks
// for the number of entries, otherwise *room says how many fit.
static amdsmi_status_t list(uint32_t *room, void **out, uint32_t have, uintptr_t first) {
  if (!out || *room > have) *room = have;
  for (uint32_t i = 0; out && i < *room; i++) out[i] = (void *)(first + i);
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_socket_handles(uint32_t *socket_count, amdsmi_socket_handle *socket_handles) {
  if (!mock_initialized()) return AMDSMI_STATUS_NOT_INIT;
  if (!socket_count) return AMDSMI_STATUS_INVAL;
  return list(socket_count, socket_handles, 1, (uintptr_t)SOCKET);
}

amdsmi_status_t amdsmi_get_socket_info(amdsmi_socket_handle socket, size_t len, char *name) {
  if (!mock_initialized()) return AMDSMI_STATUS_NOT_INIT;
  if (socket != SOCKET || !name || !len) return AMDSMI_STATUS_INVAL;
  snprintf(name, len, "AMD mock socket");
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_processor_handles(amdsmi_socket_handle socket, uint32_t *processor_count,
                                             amdsmi_processor_handle *processor_handles) {
  if (!mock_initialized()) return AMDSMI_STATUS_NOT_INIT;
  int count = gpu_count();
  if (socket != SOCKET || !processor_count) return AMDSMI_STATUS_INVAL;
  if (count < 0) return AMDSMI_STATUS_NOT_FOUND;
  return list(processor_count, processor_handles, count, FIRST_GPU);
}

amdsmi_status_t amdsmi_get_processor_type(amdsmi_processor_handle handle, processor_type_t *type) {
  QUERY(handle, type);
  *type = AMDSMI_PROCESSOR_TYPE_AMD_GPU;
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_processor_handle_from_bdf(amdsmi_bdf_t bdf, amdsmi_processor_handle *handle) {
  if (!mock_initialized()) return AMDSMI_STATUS_NOT_INIT;
  if (!handle) return AMDSMI_STATUS_INVAL;
  for (int i = 0, count = gpu_count(); i < count; i++) {
    struct gpu g;
    if (read_gpu(i, &g) == AMDSMI_STATUS_SUCCESS && g.bdf.as_uint == bdf.as_uint) {
      *handle = (amdsmi_processor_handle)(uintptr_t)(FIRST_GPU + i);
      return AMDSMI_STATUS_SUCCESS;
    }
  }
  return AMDSMI_STATUS_NOT_FOUND;
}

// ---- identity ----

amdsmi_status_t amdsmi_get_gpu_device_uuid(amdsmi_processor_handle handle, unsigned int *len, char *uuid) {
  QUERY(handle, len && uuid ? uuid : NULL);
  unsigned need = strlen(g.uuid) + 1;
  if (*len < AMDSMI_GPU_UUID_SIZE || *len < need) return AMDSMI_STATUS_INVAL;
  memcpy(uuid, g.uuid, need);
  return AMDSMI_STATUS_SUCCESS; // *len stays as given, as in AMD's library
}

amdsmi_status_t amdsmi_get_gpu_device_bdf(amdsmi_processor_handle handle, amdsmi_bdf_t *bdf) {
  QUERY(handle, bdf);
  *bdf = g.bdf;
  return AMDSMI_STATUS_SUCCESS;
}

// Unlike amdsmi_bdf_t, the ID has the domain in bits 63:32 and the partition
// in bits 31:28.
amdsmi_status_t amdsmi_get_gpu_bdf_id(amdsmi_processor_handle handle, uint64_t *id) {
  QUERY(handle, id);
  *id = (uint64_t)g.bdf.bdf.domain_number << 32 | (uint64_t)(g.slice & 15) << 28 | (g.bdf.as_uint & 0xFFFF);
  return AMDSMI_STATUS_SUCCESS;
}

// KFD node 0 is the CPU, so GPU nodes and IDs start at 1.
amdsmi_status_t amdsmi_get_gpu_kfd_info(amdsmi_processor_handle handle, amdsmi_kfd_info_t *info) {
  QUERY(handle, info);
  *info = (amdsmi_kfd_info_t){.kfd_id = g.index + 1, .node_id = g.index + 1, .current_partition_id = g.slice};
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_gpu_enumeration_info(amdsmi_processor_handle handle, amdsmi_enumeration_info_t *info) {
  QUERY(handle, info);
  *info = (amdsmi_enumeration_info_t){
      .drm_render = g.render, .drm_card = g.index, .hsa_id = g.index + 1, .hip_id = g.index, .oam_id = card_of(&g)};
  if (*g.serial) snprintf(info->hip_uuid, sizeof info->hip_uuid, "GPU-%s", g.serial);
  return AMDSMI_STATUS_SUCCESS;
}

// gfx_name turns KFD's decimal 90402 into 0x942: AMD SMI reports the digits of
// the gfx name, whose minor and stepping are hex, as a number.
static uint64_t gfx_name(unsigned target) {
  char name[32];
  snprintf(name, sizeof name, "%u%x%x", target / 10000, target / 100 % 100, target % 100);
  return strtoull(name, NULL, 16);
}

amdsmi_status_t amdsmi_get_gpu_asic_info(amdsmi_processor_handle handle, amdsmi_asic_info_t *info) {
  QUERY(handle, info);
  *info = (amdsmi_asic_info_t){.vendor_id = 0x1002,
                               .vendor_name = "AMD",
                               .subvendor_id = g.sub_vendor,
                               .device_id = g.device,
                               .oam_id = card_of(&g),
                               .num_of_compute_units = g.cus,
                               .target_graphics_version = gfx_name(g.target),
                               .subsystem_id = g.sub_device};
  snprintf(info->market_name, sizeof info->market_name, "%s", g.name);
  snprintf(info->asic_serial, sizeof info->asic_serial, "%s", g.serial);
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_gpu_board_info(amdsmi_processor_handle handle, amdsmi_board_info_t *info) {
  QUERY(handle, info);
  *info = (amdsmi_board_info_t){.manufacturer_name = "AMD"};
  snprintf(info->model_number, sizeof info->model_number, "%s", g.name);
  snprintf(info->product_name, sizeof info->product_name, "%s", g.name);
  snprintf(info->product_serial, sizeof info->product_serial, "MOCK-%04u", card_of(&g));
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_gpu_driver_info(amdsmi_processor_handle handle, amdsmi_driver_info_t *info) {
  QUERY(handle, info);
  *info = (amdsmi_driver_info_t){.driver_name = "amdgpu"};
  snprintf(info->driver_version, sizeof info->driver_version, "%s", g.driver);
  return AMDSMI_STATUS_SUCCESS;
}

// ---- partitions ----

// The driver keeps the partition modes on the card's own device, which is
// slice 0. The other slices answer NOT_SUPPORTED, and GPU Agent relies on it:
// each slice that names a mode starts another card there.
static amdsmi_status_t copy_mode(const struct gpu *g, char *out, uint32_t len, const char *mode) {
  if (g->slice || !*mode) return AMDSMI_STATUS_NOT_SUPPORTED;
  return (uint32_t)snprintf(out, len, "%s", mode) < len ? AMDSMI_STATUS_SUCCESS : AMDSMI_STATUS_INSUFFICIENT_SIZE;
}

amdsmi_status_t amdsmi_get_gpu_compute_partition(amdsmi_processor_handle handle, char *mode, uint32_t len) {
  QUERY(handle, len ? mode : NULL);
  return copy_mode(&g, mode, len, g.compute);
}

amdsmi_status_t amdsmi_get_gpu_memory_partition(amdsmi_processor_handle handle, char *mode, uint32_t len) {
  QUERY(handle, len ? mode : NULL);
  return copy_mode(&g, mode, len, g.memory);
}

// profile_valid says whether the card accepts mode, by __aqua_vanjaram_is_valid_mode
// in aqua_vanjaram.c. xcc is the XCC count of the whole card.
static bool profile_valid(int mode, unsigned xcc) {
  switch (modes[mode].type) {
  case AMDSMI_ACCELERATOR_PARTITION_SPX: return xcc > 0;
  case AMDSMI_ACCELERATOR_PARTITION_DPX: return xcc % 4 == 0;
  case AMDSMI_ACCELERATOR_PARTITION_TPX: return xcc % 3 == 0;
  case AMDSMI_ACCELERATOR_PARTITION_QPX: return xcc / 4 >= 2;
  default: return xcc > 1;
  }
}

// profile_fill describes mode as the driver's __aqua_vanjaram_get_px_mode_info
// does. Its one resource profile, the XCCs, is the one the snapshot knows, and
// it has the same index as the profile.
static void profile_fill(const struct gpu *g, int mode, unsigned xcc, uint32_t index,
                         amdsmi_accelerator_partition_profile_t *p) {
  unsigned parts = modes[mode].type == AMDSMI_ACCELERATOR_PARTITION_CPX ? xcc : modes[mode].slices;
  amdsmi_nps_caps_t caps = {.nps_flags = {.nps1_cap = 1}};
  switch (modes[mode].type) {
  case AMDSMI_ACCELERATOR_PARTITION_SPX: break;
  case AMDSMI_ACCELERATOR_PARTITION_DPX: caps.nps_flags.nps2_cap = 1; break;
  default:
    if (g->device == 0x74a0) break; // MI300A has no NPS switch
    // gfx950 (MI350 series) has NPS1 and NPS2 only, so QPX and CPX take NPS2 there and NPS4 elsewhere
    if (g->target >= 90500) caps.nps_flags.nps2_cap = 1;
    else caps.nps_flags.nps4_cap = 1;
  }
  *p = (amdsmi_accelerator_partition_profile_t){
      .profile_type = modes[mode].type, .num_partitions = parts, .memory_caps = caps, .profile_index = index,
      .num_resources = 1};
  for (unsigned i = 0; i < parts && i < AMDSMI_MAX_ACCELERATOR_PARTITIONS; i++) p->resources[i][0] = index;
}

// partition_id is an array whose first entry is the slice's own ID. It is set
// even when the profile is not supported; GPU Agent reads it in both cases.
amdsmi_status_t amdsmi_get_gpu_accelerator_partition_profile(amdsmi_processor_handle handle,
                                                             amdsmi_accelerator_partition_profile_t *profile,
                                                             uint32_t *partition_id) {
  QUERY(handle, partition_id ? profile : NULL);
  *partition_id = g.slice;
  *profile = (amdsmi_accelerator_partition_profile_t){.num_partitions = UINT32_MAX, .profile_index = UINT32_MAX};
  int mode = mode_of(&g);
  if (g.slice || mode < 0) return AMDSMI_STATUS_NOT_SUPPORTED;
  if (g.card_xcc > 1) {
    // The index is the mode's place in amdsmi_get_gpu_accelerator_partition_profile_config.
    uint32_t index = 0;
    for (int i = 0; i < mode; i++) index += profile_valid(i, g.card_xcc);
    if (profile_valid(mode, g.card_xcc)) {
      profile_fill(&g, mode, g.card_xcc, index, profile);
      return AMDSMI_STATUS_SUCCESS;
    }
  }
  profile->profile_type = modes[mode].type;
  profile->num_partitions = modes[mode].slices;
  unsigned nps = 0;
  if (sscanf(g.memory, "NPS%u", &nps) == 1) profile->memory_caps.nps_cap_mask = nps & 15;
  return AMDSMI_STATUS_SUCCESS;
}

// The modes are a property of the card, so every slice answers with the same
// list. A card the snapshot gives no XCC count for, or with one XCC, has none.
amdsmi_status_t amdsmi_get_gpu_accelerator_partition_profile_config(
    amdsmi_processor_handle handle, amdsmi_accelerator_partition_profile_config_t *config) {
  QUERY(handle, config);
  *config = (amdsmi_accelerator_partition_profile_config_t){0};
  if (g.card_xcc < 2) return AMDSMI_STATUS_NOT_SUPPORTED;
  int current = mode_of(&g);
  uint32_t n = 0;
  config->default_profile_index = UINT32_MAX;
  for (int i = 0; i < (int)(sizeof modes / sizeof *modes); i++) {
    if (!profile_valid(i, g.card_xcc)) continue;
    unsigned parts = modes[i].type == AMDSMI_ACCELERATOR_PARTITION_CPX ? g.card_xcc : modes[i].slices;
    config->resource_profiles[n] = (amdsmi_accelerator_partition_resource_profile_t){
        .profile_index = n, .resource_type = AMDSMI_ACCELERATOR_XCC,
        .partition_resource = g.card_xcc / parts, .num_partitions_share_resource = 1};
    profile_fill(&g, i, g.card_xcc, n, &config->profiles[n]);
    if (i == current) config->default_profile_index = n;
    n++;
  }
  config->num_profiles = config->num_resource_profiles = n;
  return AMDSMI_STATUS_SUCCESS;
}

// ---- memory ----

amdsmi_status_t amdsmi_get_gpu_vram_info(amdsmi_processor_handle handle, amdsmi_vram_info_t *info) {
  static const struct {
    const char *name;
    amdsmi_vram_type_t type;
  } types[] = {{"hbm", AMDSMI_VRAM_TYPE_HBM},       {"hbm2", AMDSMI_VRAM_TYPE_HBM2},
               {"hbm2e", AMDSMI_VRAM_TYPE_HBM2E},   {"hbm3", AMDSMI_VRAM_TYPE_HBM3},
               {"hbm3e", AMDSMI_VRAM_TYPE_HBM3E},   {"gddr6", AMDSMI_VRAM_TYPE_GDDR6}};
  QUERY(handle, info);
  *info = (amdsmi_vram_info_t){.vram_vendor = "AMD mock", .vram_size = g.total};
  for (size_t i = 0; i < sizeof types / sizeof *types; i++)
    if (!strcasecmp(g.vram_type, types[i].name)) info->vram_type = types[i].type;
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_gpu_vram_usage(amdsmi_processor_handle handle, amdsmi_vram_usage_t *info) {
  QUERY(handle, info);
  *info = (amdsmi_vram_usage_t){.vram_total = g.total, .vram_used = g.used};
  return AMDSMI_STATUS_SUCCESS;
}

static uint64_t heap_size(const struct gpu *g, amdsmi_memory_type_t type) {
  switch (type) {
  case AMDSMI_MEM_TYPE_VRAM: return (uint64_t)g->total << 20;
  // A snapshot without visible_vram has all VRAM visible, as the profiles do.
  case AMDSMI_MEM_TYPE_VIS_VRAM: return g->visible ? g->visible : (uint64_t)g->total << 20;
  case AMDSMI_MEM_TYPE_GTT: return g->gtt;
  }
  return 0;
}

amdsmi_status_t amdsmi_get_gpu_memory_total(amdsmi_processor_handle handle, amdsmi_memory_type_t type,
                                            uint64_t *total) {
  QUERY(handle, total);
  if (!heap_size(&g, type)) return AMDSMI_STATUS_NOT_SUPPORTED;
  *total = heap_size(&g, type);
  return AMDSMI_STATUS_SUCCESS;
}

// As in sysfs, all VRAM in use is visible and nothing uses GTT.
amdsmi_status_t amdsmi_get_gpu_memory_usage(amdsmi_processor_handle handle, amdsmi_memory_type_t type,
                                            uint64_t *used) {
  QUERY(handle, used);
  if (!heap_size(&g, type)) return AMDSMI_STATUS_NOT_SUPPORTED;
  *used = type == AMDSMI_MEM_TYPE_GTT ? 0 : (uint64_t)g.used << 20;
  return AMDSMI_STATUS_SUCCESS;
}

// The page numbers match ras/gpu_vram_bad_pages.
amdsmi_status_t amdsmi_get_gpu_bad_page_info(amdsmi_processor_handle handle, uint32_t *num_pages,
                                             amdsmi_retired_page_record_t *info) {
  QUERY(handle, num_pages);
  if (g.pages > MAX_BAD_PAGES) g.pages = MAX_BAD_PAGES;
  if (info && *num_pages < g.pages) g.pages = *num_pages;
  *num_pages = g.pages;
  for (uint32_t i = 0; info && i < g.pages; i++)
    info[i] = (amdsmi_retired_page_record_t){FIRST_BAD_PAGE + i, PAGE, AMDSMI_MEM_PAGE_STATUS_RESERVED};
  return AMDSMI_STATUS_SUCCESS;
}

// ---- errors ----

// The counters belong to the card, so any slice reports what was injected into
// all of them. GPU Agent asks only slice 0. A crashed card has taken an uncorrectable
// error: in high resolution mode the exporter has no CPER records and calls a GPU
// unhealthy by these counters only.
static uint64_t card_errors(const struct gpu *g) {
  uint64_t errors = g->ecc;
  for (int i = 0, count = gpu_count(); i < count; i++) {
    if ((unsigned)i == g->index) continue;
    struct gpu slice;
    if (read_gpu(i, &slice) == AMDSMI_STATUS_SUCCESS && slice.bdf.as_uint == g->bdf.as_uint) {
      if (UINT64_MAX - errors < slice.ecc) return UINT64_MAX;
      errors += slice.ecc;
    }
  }
  return errors || strcmp(g->status, "crashed") ? errors : 1;
}

amdsmi_status_t amdsmi_get_gpu_total_ecc_count(amdsmi_processor_handle handle, amdsmi_error_count_t *count) {
  QUERY(handle, count);
  *count = (amdsmi_error_count_t){.uncorrectable_count = card_errors(&g)};
  return AMDSMI_STATUS_SUCCESS;
}

// Injected errors are memory errors, so they all belong to the UMC block.
amdsmi_status_t amdsmi_get_gpu_ecc_count(amdsmi_processor_handle handle, amdsmi_gpu_block_t block,
                                         amdsmi_error_count_t *count) {
  QUERY(handle, count);
  if (block != AMDSMI_GPU_BLOCK_UMC) return AMDSMI_STATUS_NOT_SUPPORTED;
  *count = (amdsmi_error_count_t){.uncorrectable_count = card_errors(&g)};
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_gpu_xgmi_error_status(amdsmi_processor_handle handle, amdsmi_xgmi_status_t *xgmi) {
  QUERY(handle, xgmi);
  *xgmi = strcmp(g.status, "xgmi_link_down") ? AMDSMI_XGMI_STATUS_NO_ERRORS : AMDSMI_XGMI_STATUS_ERROR;
  return AMDSMI_STATUS_SUCCESS;
}

// A throttled GPU reports the simulator's thermal cause, held for the whole
// interval. There are no accumulated counters behind it.
amdsmi_status_t amdsmi_get_violation_status(amdsmi_processor_handle handle, amdsmi_violation_status_t *info) {
  QUERY(handle, info);
  struct timespec now;
  clock_gettime(CLOCK_REALTIME, &now);
  uint64_t ns = (uint64_t)now.tv_sec * 1000000000u + now.tv_nsec;
  memset(info, 0xFF, sizeof *info);
  info->reference_timestamp = ns / 1000;
  info->violation_timestamp = ns;
  info->active_prochot_thrm = info->active_socket_thrm = g.throttled;
  info->per_prochot_thrm = info->per_socket_thrm = g.throttled ? 100 : 0;
  info->active_ppt_pwr = info->active_vr_thrm = info->active_hbm_thrm = 0;
  info->per_ppt_pwr = info->per_vr_thrm = info->per_hbm_thrm = 0;
  return AMDSMI_STATUS_SUCCESS;
}

// A crashed GPU has one fatal error record, any other none. AMD's exporter
// calls a GPU unhealthy by its latest record, and the device plugin follows.
amdsmi_status_t amdsmi_get_gpu_cper_entries(amdsmi_processor_handle handle, uint32_t severity_mask, char *data,
                                            uint64_t *size, amdsmi_cper_hdr_t **headers, uint64_t *count,
                                            uint64_t *cursor) {
  QUERY(handle, data);
  if (!size || !headers || !count || !cursor) return AMDSMI_STATUS_INVAL;
  bool fatal = !strcmp(g.status, "crashed") && severity_mask & 1u << AMDSMI_CPER_SEV_FATAL && !*cursor;
  if (fatal && (!*count || *size < sizeof **headers)) return AMDSMI_STATUS_OUT_OF_RESOURCES;
  *count = fatal;
  *size = fatal ? sizeof **headers : 0;
  if (!fatal) return AMDSMI_STATUS_SUCCESS;

  time_t now = time(NULL);
  struct tm t;
  gmtime_r(&now, &t);
  amdsmi_cper_hdr_t record = {
      .signature = {'C', 'P', 'E', 'R'},
      .signature_end = UINT32_MAX,
      .error_severity = AMDSMI_CPER_SEV_FATAL,
      .cper_valid_bits.valid_bits.timestamp = 1,
      .record_length = sizeof record,
      .timestamp = {t.tm_sec, t.tm_min, t.tm_hour, 0, t.tm_mday, t.tm_mon + 1, t.tm_year % 100, 19 + t.tm_year / 100},
      .creator_id = "amdgpu",
      .record_id = "1",
  };
  memcpy(&record.notify_type, &(uint64_t){AMDSMI_CPER_NOTIFY_TYPE_MCE}, sizeof(uint64_t));
  memcpy(data, &record, sizeof record);
  headers[0] = (amdsmi_cper_hdr_t *)data;
  *cursor = 1;
  return AMDSMI_STATUS_SUCCESS;
}

// ---- sensors ----

amdsmi_status_t amdsmi_get_temp_metric(amdsmi_processor_handle handle, amdsmi_temperature_type_t sensor,
                                       amdsmi_temperature_metric_t metric, int64_t *celsius) {
  QUERY(handle, celsius);
  if (metric != AMDSMI_TEMP_CURRENT) return AMDSMI_STATUS_NOT_SUPPORTED;
  switch (sensor) {
  case AMDSMI_TEMPERATURE_TYPE_EDGE: *celsius = g.temp; break;
  case AMDSMI_TEMPERATURE_TYPE_HOTSPOT: *celsius = junction(&g); break;
  case AMDSMI_TEMPERATURE_TYPE_VRAM: *celsius = hbm(&g); break;
  default: return AMDSMI_STATUS_NOT_SUPPORTED;
  }
  return AMDSMI_STATUS_SUCCESS;
}

// Power is in W, but the limit is in uW. The library reports "not available" in the
// 32 bit power fields as a 16 bit 0xFFFF, which is what GPU Agent 1.5.4 tests for.
amdsmi_status_t amdsmi_get_power_info(amdsmi_processor_handle handle, amdsmi_power_info_t *info) {
  QUERY(handle, info);
  memset(info, 0xFF, sizeof *info);
  info->average_socket_power = info->current_socket_power = UINT16_MAX;
  info->socket_power = g.power;
  if (g.target == 90010) info->average_socket_power = g.power; // MI200
  if (g.target >= 90400) info->current_socket_power = g.power; // MI300 and later
  if (g.cap <= UINT32_MAX / UW_PER_W) info->power_limit = g.cap * UW_PER_W;
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_supported_power_cap(amdsmi_processor_handle handle, uint32_t *sensor_count,
                                               uint32_t *sensor_inds, amdsmi_power_cap_type_t *sensor_types) {
  QUERY(handle, sensor_inds && sensor_types ? sensor_count : NULL);
  *sensor_count = 1;
  *sensor_inds = 0;
  *sensor_types = AMDSMI_POWER_CAP_TYPE_PPT0;
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_power_cap_info(amdsmi_processor_handle handle, uint32_t sensor,
                                          amdsmi_power_cap_info_t *info) {
  QUERY(handle, info);
  if (sensor != 0) return AMDSMI_STATUS_NOT_SUPPORTED;
  uint64_t cap = (uint64_t)g.cap * UW_PER_W;
  *info = (amdsmi_power_cap_info_t){.power_cap = cap, .default_power_cap = cap, .max_power_cap = cap};
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_clock_info(amdsmi_processor_handle handle, amdsmi_clk_type_t type,
                                      amdsmi_clk_info_t *info) {
  QUERY(handle, info);
  if (type == AMDSMI_CLK_TYPE_GFX)
    *info = (amdsmi_clk_info_t){.clk = g.gfx, .min_clk = g.gfx_min, .max_clk = g.gfx_max};
  else if (type == AMDSMI_CLK_TYPE_MEM)
    *info = (amdsmi_clk_info_t){.clk = g.mem, .min_clk = g.mem_min, .max_clk = g.mem_max};
  else
    return AMDSMI_STATUS_NOT_SUPPORTED;
  return AMDSMI_STATUS_SUCCESS;
}

// The memory controller is always idle here, like mem_busy_percent in sysfs.
// The multimedia engines are not simulated; their N/A is 16 bits wide.
amdsmi_status_t amdsmi_get_gpu_activity(amdsmi_processor_handle handle, amdsmi_engine_usage_t *info) {
  QUERY(handle, info);
  *info = (amdsmi_engine_usage_t){.gfx_activity = g.util, .mm_activity = UINT16_MAX};
  return AMDSMI_STATUS_SUCCESS;
}

// PCIe MT/s of a generation, as sysfs prints link speed. Counters are not simulated.
static unsigned mt_per_s(unsigned gen) {
  static const unsigned speeds[] = {0, 2500, 5000, 8000, 16000, 32000, 64000};
  return gen < sizeof speeds / sizeof *speeds ? speeds[gen] : 0;
}

amdsmi_status_t amdsmi_get_pcie_info(amdsmi_processor_handle handle, amdsmi_pcie_info_t *info) {
  QUERY(handle, info);
  memset(info, 0, sizeof *info);
  memset(&info->pcie_metric, 0xFF, sizeof info->pcie_metric);
  info->pcie_static.slot_type = AMDSMI_CARD_FORM_FACTOR_PCIE;
  info->pcie_static.pcie_interface_version = info->pcie_static.max_pcie_interface_version = g.pcie_max_gen;
  info->pcie_static.max_pcie_width = g.pcie_max_width;
  info->pcie_static.max_pcie_speed = mt_per_s(g.pcie_max_gen);
  info->pcie_metric.pcie_width = g.pcie_width;
  info->pcie_metric.pcie_speed = mt_per_s(g.pcie_gen);
  return AMDSMI_STATUS_SUCCESS;
}

static const amd_metrics_table_header_t metrics_header = {
    .structure_size = sizeof(amdsmi_gpu_metrics_t), .format_revision = 1, .content_revision = 7,
};

amdsmi_status_t amdsmi_get_gpu_metrics_header_info(amdsmi_processor_handle handle, amd_metrics_table_header_t *header) {
  QUERY(handle, header);
  *header = metrics_header;
  return AMDSMI_STATUS_SUCCESS;
}

amdsmi_status_t amdsmi_get_gpu_metrics_info(amdsmi_processor_handle handle, amdsmi_gpu_metrics_t *m) {
  QUERY(handle, m);
  memset(m, 0xFF, sizeof *m);
  m->apu_metrics = NULL;
  m->common_header = metrics_header;
  m->temperature_edge = g.temp;
  m->temperature_hotspot = junction(&g);
  m->temperature_mem = hbm(&g);
  m->average_gfx_activity = g.util;
  m->average_umc_activity = 0;
  m->current_socket_power = g.power;
  for (int i = 0; i < AMDSMI_MAX_NUM_GFX_CLKS; i++) m->current_gfxclks[i] = g.gfx;
  m->current_uclk = g.mem;
  m->throttle_status = m->indep_throttle_status = g.throttled;
  m->pcie_link_width = g.pcie_width;
  m->pcie_link_speed = mt_per_s(g.pcie_gen) / 100; // 0.1 GT/s
  fill_links(&g, m->xgmi_link_status);
  return AMDSMI_STATUS_SUCCESS;
}

// GPU Agent takes the activity of a partitioned GPU from here. A snapshot is
// one slice already, so both tables are the same.
amdsmi_status_t amdsmi_get_gpu_partition_metrics_info(amdsmi_processor_handle handle, amdsmi_gpu_metrics_t *m) {
  return amdsmi_get_gpu_metrics_info(handle, m);
}
