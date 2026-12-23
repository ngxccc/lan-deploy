/*
 * Minimal native C hivexget backed by libhivex (zero Perl dependency).
 * Supports:
 *   hivexget <hivefile> <path> <key>
 *   hivexget <hivefile> <path>
 *
 * Matches the CLI contract used by lan-deploy's offline Windows registry probe
 * and tests without requiring hivex-perl (~39 MiB).
 */
#include <errno.h>
#include <hivex.h>
#include <inttypes.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static int print_value(hive_h *h, hive_value_h val, int with_key_prefix) {
	hive_type t = hive_t_none;
	size_t vlen = 0;
	if (hivex_value_type(h, val, &t, &vlen) != 0) {
		return -1;
	}

	if (with_key_prefix) {
		char *kname = hivex_value_key(h, val);
		if (kname != NULL) {
			printf("\"%s\"=", kname);
			free(kname);
		}
	}

	switch (t) {
	case hive_t_string:
	case hive_t_expand_string: {
		char *s = hivex_value_string(h, val);
		if (s == NULL) {
			return -1;
		}
		printf("%s\n", s);
		free(s);
		return 0;
	}
	case hive_t_dword:
	case hive_t_dword_be: {
		errno = 0;
		int32_t dv = hivex_value_dword(h, val);
		if (errno != 0) {
			return -1;
		}
		printf("%" PRIu32 "\n", (uint32_t)dv);
		return 0;
	}
	case hive_t_qword: {
		errno = 0;
		int64_t qv = hivex_value_qword(h, val);
		if (errno != 0) {
			return -1;
		}
		printf("%" PRIu64 "\n", (uint64_t)qv);
		return 0;
	}
	case hive_t_multiple_strings: {
		char **strs = hivex_value_multiple_strings(h, val);
		if (strs == NULL) {
			return -1;
		}
		for (size_t i = 0; strs[i] != NULL; i++) {
			printf("%s\n", strs[i]);
			free(strs[i]);
		}
		free(strs);
		return 0;
	}
	default: {
		char *raw = hivex_value_value(h, val, &t, &vlen);
		if (raw == NULL) {
			return -1;
		}
		for (size_t i = 0; i < vlen; i++) {
			printf("%02x", (unsigned char)raw[i]);
		}
		putchar('\n');
		free(raw);
		return 0;
	}
	}
}

int main(int argc, char **argv) {
	if (argc < 3 || argc > 4) {
		fprintf(stderr, "usage: hivexget <hivefile> <path> [key]\n");
		return 2;
	}

	const char *hive_path = argv[1];
	const char *node_path = argv[2];
	const char *key_name = (argc == 4) ? argv[3] : NULL;

	hive_h *h = hivex_open(hive_path, 0);
	if (h == NULL) {
		fprintf(stderr, "hivexget: open %s: %s\n", hive_path, strerror(errno));
		return 1;
	}

	hive_node_h node = hivex_root(h);
	if (node == 0) {
		fprintf(stderr, "hivexget: root node missing in %s\n", hive_path);
		hivex_close(h);
		return 1;
	}

	char *path_copy = strdup(node_path);
	if (path_copy == NULL) {
		hivex_close(h);
		return 1;
	}

	char *p = path_copy;
	while (*p != '\0') {
		while (*p == '\\' || *p == '/') {
			p++;
		}
		if (*p == '\0') {
			break;
		}
		char *seg = p;
		while (*p != '\0' && *p != '\\' && *p != '/') {
			p++;
		}
		if (*p != '\0') {
			*p++ = '\0';
		}
		node = hivex_node_get_child(h, node, seg);
		if (node == 0) {
			fprintf(stderr, "hivexget: key path not found: %s\n", node_path);
			free(path_copy);
			hivex_close(h);
			return 1;
		}
	}
	free(path_copy);

	if (key_name != NULL) {
		const char *lookup = (strcmp(key_name, "@") == 0) ? "" : key_name;
		hive_value_h val = hivex_node_get_value(h, node, lookup);
		if (val == 0) {
			fprintf(stderr, "hivexget: value not found: %s\n", key_name);
			hivex_close(h);
			return 1;
		}
		int rc = print_value(h, val, 0);
		hivex_close(h);
		return rc == 0 ? 0 : 1;
	}

	hive_value_h *vals = hivex_node_values(h, node);
	if (vals != NULL) {
		for (size_t i = 0; vals[i] != 0; i++) {
			(void)print_value(h, vals[i], 1);
		}
		free(vals);
	}
	hivex_close(h);
	return 0;
}
