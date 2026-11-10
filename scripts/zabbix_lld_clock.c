/* Test-only clock for an isolated native Zabbix LLD worker. */
#include <fcntl.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

static int read_text(const char *path, char *buffer, size_t size)
{
	int fd = open(path, O_RDONLY);
	if (fd < 0)
		return 0;
	ssize_t n = read(fd, buffer, size - 1);
	close(fd);
	if (n <= 0)
		return 0;
	buffer[n] = '\0';
	return 1;
}

time_t time(time_t *result)
{
	struct timespec real;
	clock_gettime(CLOCK_REALTIME, &real);
	time_t now = real.tv_sec;
	char clock[32], title[256];
	if (read_text("/lld-test/clock", clock, sizeof(clock)) &&
		read_text("/proc/self/cmdline", title, sizeof(title)) && strstr(title, "lld worker #")) {
		char *end;
		time_t test = strtoll(clock, &end, 10);
		if (end != clock && test > 0)
			now = test;
	}
	if (result != NULL)
		*result = now;
	return now;
}
