// mock-device NAME MAJOR MINOR
//
// Serves one character device through CUSE until it is killed. Major 0 lets
// the kernel pick one. Opening the device works; no operation on it does.
//
// If file descriptor 3 is a pipe, the agent holds its other end, and the
// helper exits when that end closes: the agent died, so nothing will stop it.
#define FUSE_USE_VERSION 31
#include <cuse_lowlevel.h>

#include <errno.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/stat.h>
#include <unistd.h>

static void on_open(fuse_req_t req, struct fuse_file_info *file) {
  fuse_reply_open(req, file);
}

static void on_read(fuse_req_t req, size_t size, off_t offset, struct fuse_file_info *file) {
  (void)size, (void)offset, (void)file;
  fuse_reply_err(req, EOPNOTSUPP);
}

static void on_write(fuse_req_t req, const char *data, size_t size, off_t offset, struct fuse_file_info *file) {
  (void)data, (void)size, (void)offset, (void)file;
  fuse_reply_err(req, EOPNOTSUPP);
}

static void on_ioctl(fuse_req_t req, int cmd, void *arg, struct fuse_file_info *file, unsigned flags,
                     const void *in, size_t in_size, size_t out_size) {
  (void)cmd, (void)arg, (void)file, (void)flags, (void)in, (void)in_size, (void)out_size;
  fuse_reply_err(req, ENOTTY);
}

static void *watch_agent(void *unused) {
  (void)unused;
  char byte;
  ssize_t n;
  do {
    n = read(3, &byte, 1);
  } while (n > 0 || (n < 0 && errno == EINTR));
  _exit(0); // closing /dev/cuse is what unregisters the device
}

int main(int argc, char **argv) {
  if (argc != 4) {
    fprintf(stderr, "usage: %s NAME MAJOR MINOR\n", argv[0]);
    return 2;
  }
  char name[128];
  if (snprintf(name, sizeof(name), "DEVNAME=%s", argv[1]) >= (int)sizeof(name)) {
    fprintf(stderr, "%s: name too long\n", argv[0]);
    return 2;
  }
  const char *info[] = {name};
  struct cuse_info device = {
      .dev_major = strtoul(argv[2], NULL, 10),
      .dev_minor = strtoul(argv[3], NULL, 10),
      .dev_info_argc = 1,
      .dev_info_argv = info,
      // Otherwise the kernel reads the argument of an ioctl before asking us,
      // and a caller with a bad pointer sees EFAULT instead of ENOTTY.
      .flags = CUSE_UNRESTRICTED_IOCTL,
  };
  struct stat agent;
  if (fstat(3, &agent) == 0 && S_ISFIFO(agent.st_mode)) {
    pthread_t watcher;
    if (pthread_create(&watcher, NULL, watch_agent, NULL) != 0) {
      fprintf(stderr, "%s: cannot watch the agent\n", argv[0]);
      return 1;
    }
    pthread_detach(watcher);
  }
  struct cuse_lowlevel_ops ops = {.open = on_open, .read = on_read, .write = on_write, .ioctl = on_ioctl};
  char *options[] = {argv[0], "-f", "-s", NULL}; // foreground, one thread
  return cuse_lowlevel_main(3, options, &device, &ops, NULL);
}
