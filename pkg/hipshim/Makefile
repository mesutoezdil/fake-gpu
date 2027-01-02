# libfakehip.so: HIP device and memory calls backed by the fake-gpu state.
# libamdhip64.so.7 is the same code under the soname of ROCm 7, for programs and
# tools that look for that name; it is never installed where a real one lives.
CC ?= gcc
CFLAGS ?= -O2 -Wall -Wextra -Werror -fPIC

libfakehip.so: fakehip.c fakehip.h
	$(CC) $(CFLAGS) -shared -Wl,-soname,libfakehip.so -o $@ fakehip.c -lpthread

libamdhip64.so.7: fakehip.c fakehip.h
	$(CC) $(CFLAGS) -shared -Wl,-soname,libamdhip64.so.7 -o $@ fakehip.c -lpthread

clean:
	rm -f libfakehip.so libamdhip64.so.7

.PHONY: clean
