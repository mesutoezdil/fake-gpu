// Every call amdsmi.h declares and mock.c does not implement. The header is
// its own list: with the macro below each of its prototypes defines a weak
// alias of unsupported(), and the linker prefers the definition in mock.c
// where there is one. The arguments are never looked at.
#pragma GCC diagnostic ignored "-Wattributes"      // the macro also hits the enum's typedef
#pragma GCC diagnostic ignored "-Wattribute-alias" // the aliases take arguments
#define amdsmi_status_t __attribute__((weak, alias("unsupported"))) amdsmi_status_t
#include "amdsmi.h"
#undef amdsmi_status_t

bool mock_initialized(void);

static amdsmi_status_t unsupported(void) {
  return mock_initialized() ? AMDSMI_STATUS_NOT_SUPPORTED : AMDSMI_STATUS_NOT_INIT;
}
