#include "amdsmi.h"
#include <assert.h>
#include <stdint.h>

int main(void) {
  assert(amdsmi_init(AMDSMI_INIT_AMD_GPUS) == 0);
  amdsmi_processor_handle h = (void *)0x1000;
  amdsmi_gpu_metrics_t m;
  assert(amdsmi_get_gpu_metrics_info(h, &m) == 0);
  assert(m.temperature_edge == 0 && m.temperature_hotspot == 0 && m.temperature_mem == 0);
  int64_t temp;
  assert(amdsmi_get_temp_metric(h, AMDSMI_TEMPERATURE_TYPE_VRAM, AMDSMI_TEMP_CURRENT, &temp) == 0 && temp == 0);
  amdsmi_error_count_t ecc;
  assert(amdsmi_get_gpu_total_ecc_count(h, &ecc) == 0 && ecc.uncorrectable_count == UINT64_C(4294967296));
  amdsmi_asic_info_t asic;
  assert(amdsmi_get_gpu_asic_info(h, &asic) == 0 && asic.device_id == 0x740f && asic.num_of_compute_units == 104);
  amdsmi_clk_info_t clock;
  assert(amdsmi_get_clock_info(h, AMDSMI_CLK_TYPE_MEM, &clock) == 0 && clock.max_clk == 1600);
  amdsmi_enumeration_info_t enumeration;
  assert(amdsmi_get_gpu_enumeration_info(h, &enumeration) == 0 && enumeration.drm_render == 133);
  return 0;
}
