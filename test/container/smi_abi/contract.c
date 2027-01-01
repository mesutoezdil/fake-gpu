// What a program linked against libamd_smi.so.27 gets from the state in
// state/: two cards in DPX, so GPUs 0,1 are slices of one card and 2,3 of the
// other. GPU 1 is loaded, throttled and has memory errors. The agent's side of
// the same files is checked by pkg/smistate.
#include "amdsmi.h"

#include <pthread.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

void amdsmi_free_name_value_pairs(void *);

static int failures;
#define EQ(got, want)                                                                                                 \
  do {                                                                                                                \
    long long got_ = (long long)(got), want_ = (long long)(want);                                                     \
    if (got_ != want_) failures++, printf("%s:%d: %s = %lld, want %lld\n", __FILE__, __LINE__, #got, got_, want_);    \
  } while (0)
#define SAME(got, want)                                                                                               \
  do {                                                                                                                \
    if (strcmp(got, want)) failures++, printf("%s:%d: %s = '%s', want '%s'\n", __FILE__, __LINE__, #got, got, want);  \
  } while (0)
#define OK(call) EQ(call, AMDSMI_STATUS_SUCCESS)

static amdsmi_processor_handle gpu[4];

// put replaces a state file the way the agent does.
static void put(const char *name, const char *text) {
  char path[512], tmp[512];
  snprintf(path, sizeof path, "%s/smi/%s", getenv("FAKE_GPU_STATE_DIR"), name);
  snprintf(tmp, sizeof tmp, "%s/smi/.%s", getenv("FAKE_GPU_STATE_DIR"), name);
  FILE *f = fopen(tmp, "w");
  if (!f || fputs(text, f) < 0 || fclose(f) || rename(tmp, path)) {
    perror(path);
    exit(1);
  }
}

static char *get(const char *name) {
  static char text[4096];
  char path[512];
  snprintf(path, sizeof path, "%s/smi/%s", getenv("FAKE_GPU_STATE_DIR"), name);
  FILE *f = fopen(path, "r");
  if (!f) {
    perror(path);
    exit(1);
  }
  text[fread(text, 1, sizeof text - 1, f)] = 0;
  fclose(f);
  return text;
}

// set_status rewrites the status word of one GPU.
static void set_status(const char *name, const char *from, const char *to) {
  char text[4096], *old = get(name), *at = strstr(old, from);
  if (!at) exit(printf("%s has no %s\n", name, from));
  snprintf(text, sizeof text, "%.*s%s%s", (int)(at - old), old, to, at + strlen(from));
  put(name, text);
}

static void lifecycle(void) {
  uint32_t n = 0;
  int64_t fan;
  amdsmi_power_info_t power;
  gpu[0] = (amdsmi_processor_handle)0x1000;
  amdsmi_version_t version;
  OK(amdsmi_get_lib_version(&version));
  EQ(version.major, 27);
  EQ(amdsmi_get_lib_version(NULL), AMDSMI_STATUS_INVAL);
  EQ(amdsmi_shut_down(), AMDSMI_STATUS_NOT_INIT);
  const char *text;
  OK(amdsmi_status_code_to_string(AMDSMI_STATUS_NOT_INIT, &text));
  SAME(text, "AMDSMI_STATUS_NOT_INIT");
  EQ(amdsmi_status_code_to_string(27, &text), AMDSMI_STATUS_UNKNOWN_ERROR);
  EQ(amdsmi_get_gpu_metrics_header_info(gpu[0], &(amd_metrics_table_header_t){0}), AMDSMI_STATUS_NOT_INIT);
  EQ(amdsmi_get_socket_handles(&n, NULL), AMDSMI_STATUS_NOT_INIT);
  EQ(amdsmi_get_power_info(gpu[0], &power), AMDSMI_STATUS_NOT_INIT);
  EQ(amdsmi_get_gpu_fan_speed(gpu[0], 0, &fan), AMDSMI_STATUS_NOT_INIT);

  char *dir = strdup(getenv("FAKE_GPU_STATE_DIR"));
  setenv("FAKE_GPU_STATE_DIR", "/nonexistent", 1);
  EQ(amdsmi_init(AMDSMI_INIT_AMD_GPUS), AMDSMI_STATUS_NOT_FOUND);
  setenv("FAKE_GPU_STATE_DIR", dir, 1);
  free(dir);

  OK(amdsmi_init(AMDSMI_INIT_AMD_GPUS));
  OK(amdsmi_init(AMDSMI_INIT_AMD_GPUS));
  OK(amdsmi_shut_down());
  OK(amdsmi_get_power_info(gpu[0], &power)); // one user is left
  EQ(amdsmi_get_gpu_fan_speed(gpu[0], 0, &fan), AMDSMI_STATUS_NOT_SUPPORTED);
}

static void enumeration(void) {
  amdsmi_socket_handle socket[2];
  uint32_t n = 0;
  OK(amdsmi_get_socket_handles(&n, NULL));
  EQ(n, 1);
  OK(amdsmi_get_socket_handles(&n, socket));
  n = 0;
  OK(amdsmi_get_processor_handles(socket[0], &n, NULL));
  EQ(n, 4);
  amdsmi_processor_handle two[3] = {0};
  n = 2;
  OK(amdsmi_get_processor_handles(socket[0], &n, two));
  EQ(n, 2);
  EQ(two[2] == NULL, 1);
  n = 4;
  OK(amdsmi_get_processor_handles(socket[0], &n, gpu));

  processor_type_t type;
  OK(amdsmi_get_processor_type(gpu[3], &type));
  EQ(type, AMDSMI_PROCESSOR_TYPE_AMD_GPU);
  EQ(amdsmi_get_processor_type((char *)gpu[3] + 1, &type), AMDSMI_STATUS_INVAL);
  EQ(amdsmi_get_processor_type(NULL, &type), AMDSMI_STATUS_INVAL);
  EQ(amdsmi_get_processor_type(gpu[0], NULL), AMDSMI_STATUS_INVAL);
}

static void identity(void) {
  amdsmi_bdf_t bdf;
  amdsmi_processor_handle found = NULL;
  OK(amdsmi_get_gpu_device_bdf(gpu[2], &bdf));
  EQ(bdf.bdf.domain_number, 1);
  EQ(bdf.bdf.bus_number, 0x26);
  OK(amdsmi_get_processor_handle_from_bdf(bdf, &found));
  EQ(found == gpu[2], 1);

  char uuid[AMDSMI_GPU_UUID_SIZE], other[AMDSMI_GPU_UUID_SIZE];
  uint32_t len = sizeof uuid;
  OK(amdsmi_get_gpu_device_uuid(gpu[0], &len, uuid));
  EQ(strlen(uuid), 36);
  len = sizeof other;
  OK(amdsmi_get_gpu_device_uuid(gpu[1], &len, other));
  EQ(strcmp(uuid, other) != 0, 1);
  len = AMDSMI_GPU_UUID_SIZE - 1;
  EQ(amdsmi_get_gpu_device_uuid(gpu[0], &len, uuid), AMDSMI_STATUS_INVAL);
  EQ(len, AMDSMI_GPU_UUID_SIZE - 1);

  amdsmi_asic_info_t asic;
  OK(amdsmi_get_gpu_asic_info(gpu[3], &asic));
  SAME(asic.market_name, "AMD Instinct MI300X");
  SAME(asic.asic_serial, "9c4f000000000002");
  EQ(asic.device_id, 0x74a1);
  EQ(asic.subvendor_id, 0x1002);
  EQ(asic.subsystem_id, 0x74a2);
  EQ(asic.num_of_compute_units, 152);
  EQ(asic.target_graphics_version, 0x942);
  EQ(asic.oam_id, 1);

  amdsmi_driver_info_t driver;
  OK(amdsmi_get_gpu_driver_info(gpu[0], &driver));
  SAME(driver.driver_version, "6.19.4");
  SAME(driver.driver_name, "amdgpu");

  amdsmi_board_info_t first, second;
  OK(amdsmi_get_gpu_board_info(gpu[0], &first));
  OK(amdsmi_get_gpu_board_info(gpu[1], &second));
  SAME(first.product_serial, "MOCK-0000");
  SAME(second.product_serial, "MOCK-0000");

  amdsmi_enumeration_info_t ids;
  OK(amdsmi_get_gpu_enumeration_info(gpu[3], &ids));
  EQ(ids.drm_render, 131);
  EQ(ids.drm_card, 3);
  EQ(ids.hsa_id, 4);
  SAME(ids.hip_uuid, "GPU-9c4f000000000002");
}

static void profiles(void);

// Only slice 0 names the modes: GPU Agent takes every slice that does for a
// card of its own, and drops it when the card exists already.
static void partitions(void) {
  for (uint32_t i = 0; i < 4; i++) {
    amdsmi_kfd_info_t kfd;
    amdsmi_accelerator_partition_profile_t profile;
    uint32_t id[AMDSMI_MAX_ACCELERATOR_PARTITIONS] = {99}, slice = i % 2;
    uint64_t bdfid;
    char mode[8] = "";
    OK(amdsmi_get_gpu_kfd_info(gpu[i], &kfd));
    EQ(kfd.kfd_id, i + 1);
    EQ(kfd.current_partition_id, slice);
    OK(amdsmi_get_gpu_bdf_id(gpu[i], &bdfid));
    EQ(bdfid, (i < 2 ? 0x500 : 0x100002600) | (uint64_t)slice << 28);

    amdsmi_status_t want = slice ? AMDSMI_STATUS_NOT_SUPPORTED : AMDSMI_STATUS_SUCCESS;
    EQ(amdsmi_get_gpu_accelerator_partition_profile(gpu[i], &profile, id), want);
    EQ(id[0], slice);
    EQ(amdsmi_get_gpu_compute_partition(gpu[i], mode, sizeof mode), want);
    SAME(mode, slice ? "" : "DPX");
    EQ(amdsmi_get_gpu_memory_partition(gpu[i], mode, sizeof mode), want);
    if (slice) continue;
    SAME(mode, "NPS2");
    EQ(amdsmi_get_gpu_memory_partition(gpu[i], mode, 4), AMDSMI_STATUS_INSUFFICIENT_SIZE);
    EQ(profile.profile_type, AMDSMI_ACCELERATOR_PARTITION_DPX);
    EQ(profile.num_partitions, 2);
    EQ(profile.memory_caps.nps_flags.nps2_cap, 1);
    EQ(profile.memory_caps.nps_cap_mask, 3);
    EQ(profile.profile_index, 1);
  }
  profiles();
}

// A DPX card of 8 XCCs lists SPX, DPX, QPX and CPX, on every slice.
static void profiles(void) {
  static const struct {
    amdsmi_accelerator_partition_type_t type;
    uint32_t parts, caps, xcc;
  } want[] = {{AMDSMI_ACCELERATOR_PARTITION_SPX, 1, 1, 8},
              {AMDSMI_ACCELERATOR_PARTITION_DPX, 2, 3, 4},
              {AMDSMI_ACCELERATOR_PARTITION_QPX, 4, 5, 2},
              {AMDSMI_ACCELERATOR_PARTITION_CPX, 8, 5, 1}};
  for (uint32_t i = 0; i < 4; i++) {
    amdsmi_accelerator_partition_profile_config_t config;
    OK(amdsmi_get_gpu_accelerator_partition_profile_config(gpu[i], &config));
    EQ(config.num_profiles, 4);
    EQ(config.num_resource_profiles, 4);
    EQ(config.default_profile_index, 1);
    for (uint32_t k = 0; k < 4; k++) {
      EQ(config.profiles[k].profile_type, want[k].type);
      EQ(config.profiles[k].num_partitions, want[k].parts);
      EQ(config.profiles[k].memory_caps.nps_cap_mask, want[k].caps);
      EQ(config.profiles[k].profile_index, k);
      EQ(config.profiles[k].num_resources, 1);
      EQ(config.profiles[k].resources[want[k].parts - 1][0], k);
      EQ(config.resource_profiles[k].profile_index, k);
      EQ(config.resource_profiles[k].resource_type, AMDSMI_ACCELERATOR_XCC);
      EQ(config.resource_profiles[k].partition_resource, want[k].xcc);
      EQ(config.resource_profiles[k].num_partitions_share_resource, 1);
    }
  }
}

static void memory(void) {
  uint64_t v;
  OK(amdsmi_get_gpu_memory_total(gpu[1], AMDSMI_MEM_TYPE_VRAM, &v));
  EQ(v, 98304ull << 20);
  OK(amdsmi_get_gpu_memory_total(gpu[1], AMDSMI_MEM_TYPE_VIS_VRAM, &v));
  EQ(v, 65536ull << 20);
  OK(amdsmi_get_gpu_memory_total(gpu[1], AMDSMI_MEM_TYPE_GTT, &v));
  EQ(v, 512000ull << 20);
  OK(amdsmi_get_gpu_memory_usage(gpu[1], AMDSMI_MEM_TYPE_VRAM, &v));
  EQ(v, 4096ull << 20);
  OK(amdsmi_get_gpu_memory_usage(gpu[1], AMDSMI_MEM_TYPE_VIS_VRAM, &v));
  EQ(v, 4096ull << 20);
  OK(amdsmi_get_gpu_memory_usage(gpu[1], AMDSMI_MEM_TYPE_GTT, &v));
  EQ(v, 0);

  amdsmi_vram_info_t info;
  amdsmi_vram_usage_t usage;
  OK(amdsmi_get_gpu_vram_info(gpu[1], &info));
  EQ(info.vram_type, AMDSMI_VRAM_TYPE_HBM3);
  EQ(info.vram_size, 98304);
  OK(amdsmi_get_gpu_vram_usage(gpu[1], &usage));
  EQ(usage.vram_used, 4096);

  amdsmi_retired_page_record_t page[4];
  memset(page, 0xAB, sizeof page);
  uint32_t n = 0;
  OK(amdsmi_get_gpu_bad_page_info(gpu[1], &n, NULL));
  EQ(n, 5);
  n = 3;
  OK(amdsmi_get_gpu_bad_page_info(gpu[1], &n, page));
  EQ(n, 3);
  EQ(page[2].page_address, 0x1002);
  EQ(page[3].page_size, 0xABABABABABABABAB);

  amdsmi_error_count_t ecc;
  OK(amdsmi_get_gpu_total_ecc_count(gpu[1], &ecc));
  EQ(ecc.uncorrectable_count, 7);
  OK(amdsmi_get_gpu_ecc_count(gpu[1], AMDSMI_GPU_BLOCK_UMC, &ecc));
  EQ(ecc.uncorrectable_count, 7);
  OK(amdsmi_get_gpu_ecc_count(gpu[0], AMDSMI_GPU_BLOCK_UMC, &ecc)); // same card
  EQ(ecc.uncorrectable_count, 7);
  OK(amdsmi_get_gpu_total_ecc_count(gpu[2], &ecc));
  EQ(ecc.uncorrectable_count, 0);
  EQ(amdsmi_get_gpu_ecc_count(gpu[1], AMDSMI_GPU_BLOCK_GFX, &ecc), AMDSMI_STATUS_NOT_SUPPORTED);
}

static void sensors(void) {
  int64_t c;
  OK(amdsmi_get_temp_metric(gpu[1], AMDSMI_TEMPERATURE_TYPE_EDGE, AMDSMI_TEMP_CURRENT, &c));
  EQ(c, 72);
  OK(amdsmi_get_temp_metric(gpu[1], AMDSMI_TEMPERATURE_TYPE_JUNCTION, AMDSMI_TEMP_CURRENT, &c));
  EQ(c, 78);
  OK(amdsmi_get_temp_metric(gpu[1], AMDSMI_TEMPERATURE_TYPE_VRAM, AMDSMI_TEMP_CURRENT, &c));
  EQ(c, 68);
  EQ(amdsmi_get_temp_metric(gpu[1], AMDSMI_TEMPERATURE_TYPE_EDGE, AMDSMI_TEMP_CRITICAL, &c), AMDSMI_STATUS_NOT_SUPPORTED);

  amdsmi_power_info_t power;
  OK(amdsmi_get_power_info(gpu[1], &power));
  EQ(power.socket_power, 321);
  EQ(power.current_socket_power, 321);
  EQ(power.average_socket_power, UINT16_MAX);
  EQ(power.power_limit, 750000000);
  uint32_t count = 0, index[2] = {9, 9};
  amdsmi_power_cap_type_t type[2];
  amdsmi_power_cap_info_t cap;
  OK(amdsmi_get_supported_power_cap(gpu[1], &count, index, type));
  EQ(count, 1);
  EQ(type[0], AMDSMI_POWER_CAP_TYPE_PPT0);
  OK(amdsmi_get_power_cap_info(gpu[1], index[0], &cap));
  EQ(cap.power_cap, 750000000);

  amdsmi_clk_info_t clock;
  OK(amdsmi_get_clock_info(gpu[1], AMDSMI_CLK_TYPE_GFX, &clock));
  EQ(clock.clk, 1700);
  EQ(clock.min_clk, 500);
  EQ(clock.max_clk, 2100);
  OK(amdsmi_get_clock_info(gpu[1], AMDSMI_CLK_TYPE_MEM, &clock));
  EQ(clock.clk, 1200);
  EQ(clock.min_clk, 900);
  EQ(amdsmi_get_clock_info(gpu[1], AMDSMI_CLK_TYPE_SOC, &clock), AMDSMI_STATUS_NOT_SUPPORTED);

  amdsmi_pcie_info_t pcie;
  OK(amdsmi_get_pcie_info(gpu[1], &pcie));
  EQ(pcie.pcie_static.max_pcie_speed, 16000);
  EQ(pcie.pcie_metric.pcie_speed, 16000);
  EQ(pcie.pcie_static.pcie_interface_version, 4);

  amdsmi_engine_usage_t usage;
  OK(amdsmi_get_gpu_activity(gpu[1], &usage));
  EQ(usage.gfx_activity, 88);

  amdsmi_violation_status_t violation;
  OK(amdsmi_get_violation_status(gpu[1], &violation));
  EQ(violation.active_socket_thrm, 1);
  EQ(violation.per_socket_thrm, 100);
  EQ(violation.per_prochot_thrm, 100);
  EQ(violation.acc_ppt_pwr, UINT64_MAX);
  OK(amdsmi_get_violation_status(gpu[0], &violation));
  EQ(violation.active_socket_thrm, 0);

  amdsmi_gpu_metrics_t m;
  OK(amdsmi_get_gpu_metrics_info(gpu[1], &m));
  amd_metrics_table_header_t header;
  OK(amdsmi_get_gpu_metrics_header_info(gpu[1], &header));
  EQ(amdsmi_get_gpu_metrics_header_info(gpu[1], NULL), AMDSMI_STATUS_INVAL);
  EQ(header.structure_size, m.common_header.structure_size);
  EQ(header.format_revision, m.common_header.format_revision);
  EQ(header.content_revision, m.common_header.content_revision);
  EQ(m.temperature_edge, 72);
  EQ(m.average_gfx_activity, 88);
  EQ(m.current_socket_power, 321);
  EQ(m.current_gfxclk, UINT16_MAX);
  EQ(m.current_gfxclks[0], 1700);
  EQ(m.current_uclk, 1200);
  EQ(m.throttle_status, 1);
  EQ(m.vcn_activity[0], UINT16_MAX); // not simulated, so not available
  EQ(m.pcie_replay_count_acc, UINT64_MAX);
  EQ(m.xgmi_read_data_acc[0], UINT64_MAX);
  EQ(m.apu_metrics == NULL, 1);

  OK(amdsmi_get_gpu_partition_metrics_info(gpu[1], &m));
  EQ(m.average_gfx_activity, 88);
}

// One link to the other card; the slices of a card are no peers.
static void links(void) {
  amdsmi_gpu_metrics_t m;
  amdsmi_xgmi_status_t error;
  OK(amdsmi_get_gpu_metrics_info(gpu[0], &m));
  EQ(m.xgmi_link_status[0], 1);
  EQ(m.xgmi_link_status[1], UINT16_MAX);

  set_status("gpu1", "ecc_error", "xgmi_link_down");
  OK(amdsmi_gpu_xgmi_error_status(gpu[1], &error));
  EQ(error, AMDSMI_XGMI_STATUS_ERROR);
  OK(amdsmi_get_gpu_metrics_info(gpu[0], &m));
  EQ(m.xgmi_link_status[0], 1);
  OK(amdsmi_get_gpu_metrics_info(gpu[1], &m));
  EQ(m.xgmi_link_status[0], 0);
  OK(amdsmi_get_gpu_metrics_info(gpu[2], &m));
  EQ(m.xgmi_link_status[0], 0);
  set_status("gpu1", "xgmi_link_down", "ecc_error");

  // A card of another hive is no peer, whatever its state.
  set_status("gpu0", "hive 0x11", "hive 0x22");
  OK(amdsmi_get_gpu_metrics_info(gpu[0], &m));
  EQ(m.xgmi_link_status[0], UINT16_MAX);
  set_status("gpu0", "hive 0x22", "hive 0x11");

  // Snapshots without a hive line belong to no hive, so no two of them are peers.
  char saved[3][4096];
  const char *names[] = {"gpu0", "gpu1", "gpu2"};
  put("count", "3\n");
  for (int i = 0; i < 3; i++) {
    snprintf(saved[i], sizeof saved[i], "%s", get(names[i]));
    set_status(names[i], "hive 0x11", "");
    OK(amdsmi_get_gpu_metrics_info(gpu[i], &m));
    for (int slot = 0; slot < AMDSMI_MAX_NUM_XGMI_LINKS; slot++) EQ(m.xgmi_link_status[slot], UINT16_MAX);
  }
  for (int i = 0; i < 3; i++) put(names[i], saved[i]);
  put("count", "4\n");
}

// A crash leaves one fatal record and one uncorrectable error, read once per cursor and gone on recovery.
static void error_records(void) {
  char data[1024];
  amdsmi_cper_hdr_t *record[4];
  uint64_t size = sizeof data, count = 4, cursor = 0;
  uint32_t fatal = 1u << AMDSMI_CPER_SEV_FATAL;
  OK(amdsmi_get_gpu_cper_entries(gpu[0], fatal, data, &size, record, &count, &cursor));
  EQ(count, 0);
  EQ(size, 0);

  set_status("gpu0", "healthy", "crashed");
  size = sizeof data, count = 4;
  OK(amdsmi_get_gpu_cper_entries(gpu[0], fatal, data, &size, record, &count, &cursor));
  EQ(count, 1);
  EQ(size, sizeof *record[0]);
  if (count == 1) {
    EQ(memcmp(record[0]->signature, "CPER", 4), 0);
    EQ(record[0]->error_severity, AMDSMI_CPER_SEV_FATAL);
    EQ(record[0]->record_length, size);
    EQ(record[0]->timestamp.century, 20);
  }
  size = sizeof data, count = 4;
  OK(amdsmi_get_gpu_cper_entries(gpu[0], fatal, data, &size, record, &count, &cursor));
  EQ(count, 0);
  size = sizeof data, count = 4, cursor = 0;
  OK(amdsmi_get_gpu_cper_entries(gpu[0], ~fatal, data, &size, record, &count, &cursor));
  EQ(count, 0);
  size = 8, count = 4;
  EQ(amdsmi_get_gpu_cper_entries(gpu[0], fatal, data, &size, record, &count, &cursor), AMDSMI_STATUS_OUT_OF_RESOURCES);
  set_status("gpu0", "crashed", "healthy");

  // High resolution mode has no records, so a crashed card with no errors reads one.
  amdsmi_error_count_t ecc;
  set_status("gpu2", "healthy", "crashed");
  OK(amdsmi_get_gpu_ecc_count(gpu[2], AMDSMI_GPU_BLOCK_UMC, &ecc));
  EQ(ecc.uncorrectable_count, 1);
  set_status("gpu2", "crashed", "healthy");
  OK(amdsmi_get_gpu_ecc_count(gpu[2], AMDSMI_GPU_BLOCK_UMC, &ecc));
  EQ(ecc.uncorrectable_count, 0);
}

// Snapshots of agents before the key lines, and broken ones.
static void odd_files(void) {
  char saved[4096];
  uint64_t v;
  amdsmi_asic_info_t asic;
  amdsmi_accelerator_partition_profile_t profile;
  uint32_t id[AMDSMI_MAX_ACCELERATOR_PARTITIONS];
  snprintf(saved, sizeof saved, "%s", get("gpu0"));
  put("gpu0", "40 100 300 5 300 65536 0 500 1600\nAMD Instinct MI210\nu\n0000:03:00.0\nhealthy 0 0\n29711 104 90010 128 1700 1600\n");
  OK(amdsmi_get_gpu_asic_info(gpu[0], &asic));
  EQ(asic.target_graphics_version, 0x90a);
  amdsmi_power_info_t power;
  OK(amdsmi_get_power_info(gpu[0], &power));
  EQ(power.current_socket_power, UINT16_MAX);
  EQ(power.average_socket_power, 100);
  EQ(amdsmi_get_gpu_memory_total(gpu[0], AMDSMI_MEM_TYPE_GTT, &v), AMDSMI_STATUS_NOT_SUPPORTED);
  EQ(amdsmi_get_gpu_accelerator_partition_profile(gpu[0], &profile, id), AMDSMI_STATUS_NOT_SUPPORTED);
  amdsmi_accelerator_partition_profile_config_t config;
  EQ(amdsmi_get_gpu_accelerator_partition_profile_config(gpu[0], &config), AMDSMI_STATUS_NOT_SUPPORTED);
  put("gpu0", "40 100 300 5 300 65536 0 500 1600\nname\nu\n0000:03:00.0\n");
  OK(amdsmi_get_gpu_asic_info(gpu[0], &asic));

  put("gpu0", "40 100 300 5 300 65536 4294967297 500 1600\nname\nu\n0000:03:00.0\nhealthy 0 1025\n");
  amdsmi_error_count_t ecc;
  OK(amdsmi_get_gpu_total_ecc_count(gpu[0], &ecc));
  EQ(ecc.uncorrectable_count, 4294967297ULL);
  uint32_t pages;
  OK(amdsmi_get_gpu_bad_page_info(gpu[0], &pages, NULL));
  EQ(pages, 1024);

  static char lines[4000];
  memset(lines, 'x', sizeof lines - 1);
  const char *broken[] = {"", "1 2 3\nname\nu\nbdf\n", lines,
                          "40 100 300 5 300 65536 0 500 1600\nname\nu\n0000:03:00.0\nhealthy 0 -1\n",
                          "40 100 300 5 300 65536 0 500 1600\nname\nu\nffffffffff:fff:ff.f\nhealthy 0 0\n",
                          "40 100 300 5 300 65536 0 500 1600\nname\nu\n0000:03:20.0\nhealthy 0 0\n",
                          "40 100 300 5 300 65536 0 500 1600\nname\nu\n0000:03:00.8\nhealthy 0 0\n"};
  for (size_t i = 0; i < sizeof broken / sizeof *broken; i++) {
    put("gpu0", broken[i]);
    EQ(amdsmi_get_gpu_asic_info(gpu[0], &asic), AMDSMI_STATUS_UNEXPECTED_DATA);
  }

  // A negative counter is clamped, not a reason to refuse the snapshot.
  put("gpu0", "-5 100 300 5 300 65536 0 500 1600\nname\nu\n0000:03:00.0\nhealthy 0 0\n");
  amdsmi_gpu_metrics_t clamped;
  OK(amdsmi_get_gpu_metrics_info(gpu[0], &clamped));
  EQ(clamped.temperature_edge, 0);
  EQ(clamped.average_gfx_activity, 5);

  // A snapshot longer than the read buffer is refused, not cut short.
  static char big[5000];
  int used = snprintf(big, sizeof big, "40 100 300 5 300 65536 0 500 1600\nname\nu\n0000:03:00.0\nhealthy 0 0\n");
  memset(big + used, '#', sizeof big - 1 - (size_t)used);
  big[sizeof big - 1] = 0;
  put("gpu0", big);
  EQ(amdsmi_get_gpu_asic_info(gpu[0], &asic), AMDSMI_STATUS_UNEXPECTED_DATA);
  put("gpu0", saved);

  put("count", "3\n"); // the node moved to a smaller profile
  EQ(amdsmi_get_gpu_asic_info(gpu[3], &asic), AMDSMI_STATUS_INVAL);
  put("count", "4\n");
}

// Readers must never see a half-written snapshot, nor race with a caller that
// initializes and shuts down.
static atomic_bool stop;
static atomic_int mixed;

static void *reader(void *handle) {
  while (!stop) {
    amdsmi_gpu_metrics_t m;
    if (amdsmi_get_gpu_metrics_info(handle, &m) || m.temperature_edge != m.current_socket_power ||
        m.temperature_edge != m.average_gfx_activity || m.temperature_edge != m.current_gfxclks[0])
      mixed++;
  }
  return NULL;
}

static void *user(void *unused) {
  while (!stop) {
    amdsmi_init(AMDSMI_INIT_AMD_GPUS);
    amdsmi_shut_down();
  }
  return unused;
}

static void concurrency(void) {
  pthread_t thread[5];
  char text[256];
  for (int v = 10; v < 510; v++) {
    snprintf(text, sizeof text, "%d %d 750 %d 0 1 0 %d 1300\nn\nu\n0000:05:00.0\nhealthy 0 0\n", v, v, v, v);
    put("gpu0", text);
    if (v == 10)
      for (int i = 0; i < 5; i++) pthread_create(&thread[i], NULL, i < 4 ? reader : user, gpu[0]);
  }
  stop = true;
  for (int i = 0; i < 5; i++) pthread_join(thread[i], NULL);
  EQ(mixed, 0);
}

int main(void) {
  lifecycle();
  enumeration();
  identity();
  partitions();
  memory();
  sensors();
  links();
  error_records();
  odd_files();
  concurrency();
  amdsmi_free_name_value_pairs(NULL);
  OK(amdsmi_shut_down());
  EQ(amdsmi_get_gpu_total_ecc_count(gpu[0], &(amdsmi_error_count_t){0}), AMDSMI_STATUS_NOT_INIT);
  EQ(amdsmi_shut_down(), AMDSMI_STATUS_NOT_INIT);
  if (failures) return 1;
  puts("contract holds");
  return 0;
}
