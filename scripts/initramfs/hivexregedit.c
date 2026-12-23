/*
 * Minimal zero-Perl implementation of `hivexregedit --merge <hive> <regfile>`
 * linked directly against libhivex so the Alpine PXE initramfs does not need
 * the ~39 MiB Perl runtime.
 *
 * Supports Windows Registry Editor Version 5.00 merge semantics used by
 * lan-deploy (creating missing key path components and setting individual
 * values via hivex_node_set_value without clobbering sibling values).
 */

#include <ctype.h>
#include <errno.h>
#include <hivex.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static void die(const char *msg) {
    fprintf(stderr, "hivexregedit: %s\n", msg);
    exit(1);
}

static char *trim_end(char *s) {
    size_t n = strlen(s);
    while (n > 0 && (s[n - 1] == '\r' || s[n - 1] == '\n' || s[n - 1] == ' ' || s[n - 1] == '\t')) {
        s[--n] = '\0';
    }
    return s;
}

static char *skip_ws(char *s) {
    while (*s == ' ' || *s == '\t') {
        s++;
    }
    return s;
}

static hive_node_h ensure_key_path(hive_h *h, const char *path) {
    hive_node_h cur = hivex_root(h);
    if (cur == 0) {
        die("hivex_root failed");
    }
    char *dup = strdup(path);
    if (!dup) {
        die("out of memory");
    }
    char *p = dup;
    while (*p == '\\') {
        p++;
    }
    while (*p != '\0') {
        char *sep = strchr(p, '\\');
        if (sep) {
            *sep = '\0';
        }
        if (*p != '\0') {
            hive_node_h child = hivex_node_get_child(h, cur, p);
            if (child == 0) {
                child = hivex_node_add_child(h, cur, p);
                if (child == 0) {
                    fprintf(stderr, "hivexregedit: failed to create subkey '%s': %s\n", p, strerror(errno));
                    free(dup);
                    exit(1);
                }
            }
            cur = child;
        }
        if (!sep) {
            break;
        }
        p = sep + 1;
    }
    free(dup);
    return cur;
}

static int parse_hex_byte(const char *s, uint8_t *out) {
    if (!isxdigit((unsigned char)s[0]) || !isxdigit((unsigned char)s[1])) {
        return -1;
    }
    char buf[3] = {s[0], s[1], '\0'};
    *out = (uint8_t)strtoul(buf, NULL, 16);
    return 0;
}

static uint8_t *parse_hex_list(const char *s, size_t *out_len) {
    size_t cap = 64;
    size_t len = 0;
    uint8_t *buf = malloc(cap);
    if (!buf) {
        die("out of memory");
    }
    const char *p = s;
    while (*p != '\0') {
        while (*p == ' ' || *p == '\t' || *p == ',') {
            p++;
        }
        if (*p == '\0') {
            break;
        }
        uint8_t b = 0;
        if (parse_hex_byte(p, &b) != 0) {
            fprintf(stderr, "hivexregedit: invalid hex byte near '%s'\n", p);
            free(buf);
            exit(1);
        }
        if (len == cap) {
            cap *= 2;
            uint8_t *nb = realloc(buf, cap);
            if (!nb) {
                free(buf);
                die("out of memory");
            }
            buf = nb;
        }
        buf[len++] = b;
        p += 2;
    }
    *out_len = len;
    return buf;
}

static uint8_t *encode_ascii_utf16le(const char *s, size_t *out_len) {
    size_t slen = strlen(s);
    size_t bytes = (slen + 1) * 2;
    uint8_t *buf = calloc(1, bytes);
    if (!buf) {
        die("out of memory");
    }
    for (size_t i = 0; i < slen; i++) {
        buf[i * 2] = (uint8_t)s[i];
        buf[i * 2 + 1] = 0;
    }
    *out_len = bytes;
    return buf;
}

static char *read_logical_line(FILE *fp) {
    size_t cap = 256;
    size_t len = 0;
    char *acc = malloc(cap);
    if (!acc) {
        die("out of memory");
    }
    acc[0] = '\0';

    char chunk[4096];
    int got_any = 0;
    while (fgets(chunk, sizeof(chunk), fp) != NULL) {
        got_any = 1;
        trim_end(chunk);
        size_t clen = strlen(chunk);
        int cont = (clen > 0 && chunk[clen - 1] == '\\');
        if (cont) {
            chunk[--clen] = '\0';
        }
        const char *add = (len > 0) ? skip_ws(chunk) : chunk;
        size_t alen = strlen(add);
        if (len + alen + 1 > cap) {
            while (len + alen + 1 > cap) {
                cap *= 2;
            }
            char *na = realloc(acc, cap);
            if (!na) {
                free(acc);
                die("out of memory");
            }
            acc = na;
        }
        memcpy(acc + len, add, alen + 1);
        len += alen;
        if (!cont) {
            break;
        }
    }
    if (!got_any) {
        free(acc);
        return NULL;
    }
    return acc;
}

static void apply_value_line(hive_h *h, hive_node_h node, char *line) {
    char *p = skip_ws(line);
    char *key_name = NULL;
    if (*p == '@') {
        key_name = strdup("");
        p++;
    } else if (*p == '"') {
        p++;
        size_t cap = strlen(p) + 1;
        key_name = malloc(cap);
        if (!key_name) {
            die("out of memory");
        }
        size_t k = 0;
        while (*p != '\0' && *p != '"') {
            if (*p == '\\' && (p[1] == '\\' || p[1] == '"')) {
                p++;
            }
            key_name[k++] = *p++;
        }
        if (*p != '"') {
            free(key_name);
            die("unterminated value name quote");
        }
        key_name[k] = '\0';
        p++;
    } else {
        return;
    }

    p = skip_ws(p);
    if (*p != '=') {
        free(key_name);
        die("expected '=' after value name");
    }
    p = skip_ws(p + 1);

    hive_type vtype = hive_t_REG_NONE;
    uint8_t *vdata = NULL;
    size_t vlen = 0;

    if (strncmp(p, "hex(", 4) == 0) {
        char *endp = NULL;
        unsigned long t = strtoul(p + 4, &endp, 16);
        if (!endp || endp[0] != ')' || endp[1] != ':') {
            free(key_name);
            die("invalid hex(type): syntax");
        }
        vtype = (hive_type)t;
        vdata = parse_hex_list(endp + 2, &vlen);
    } else if (strncmp(p, "hex:", 4) == 0) {
        vtype = hive_t_REG_BINARY;
        vdata = parse_hex_list(p + 4, &vlen);
    } else if (strncmp(p, "dword:", 6) == 0) {
        unsigned long val = strtoul(p + 6, NULL, 16);
        vtype = hive_t_REG_DWORD;
        vlen = 4;
        vdata = malloc(4);
        if (!vdata) {
            free(key_name);
            die("out of memory");
        }
        vdata[0] = (uint8_t)(val & 0xff);
        vdata[1] = (uint8_t)((val >> 8) & 0xff);
        vdata[2] = (uint8_t)((val >> 16) & 0xff);
        vdata[3] = (uint8_t)((val >> 24) & 0xff);
    } else if (*p == '"') {
        p++;
        size_t cap = strlen(p) + 1;
        char *str = malloc(cap);
        if (!str) {
            free(key_name);
            die("out of memory");
        }
        size_t k = 0;
        while (*p != '\0' && *p != '"') {
            if (*p == '\\' && (p[1] == '\\' || p[1] == '"')) {
                p++;
            }
            str[k++] = *p++;
        }
        str[k] = '\0';
        vtype = hive_t_REG_SZ;
        vdata = encode_ascii_utf16le(str, &vlen);
        free(str);
    } else {
        free(key_name);
        fprintf(stderr, "hivexregedit: unsupported value syntax: %s\n", p);
        exit(1);
    }

    hive_set_value sv;
    sv.key = key_name;
    sv.t = vtype;
    sv.len = vlen;
    sv.value = (char *)vdata;
    if (hivex_node_set_value(h, node, &sv, 0) != 0) {
        fprintf(stderr, "hivexregedit: hivex_node_set_value('%s') failed: %s\n", key_name, strerror(errno));
        free(vdata);
        free(key_name);
        exit(1);
    }
    free(vdata);
    free(key_name);
}

int main(int argc, char **argv) {
    if (argc != 4 || strcmp(argv[1], "--merge") != 0) {
        fprintf(stderr, "Usage: %s --merge <hivefile> <regfile>\n", argv[0]);
        return 2;
    }

    const char *hive_path = argv[2];
    const char *reg_path = argv[3];

    hive_h *h = hivex_open(hive_path, HIVEX_OPEN_WRITE);
    if (!h) {
        fprintf(stderr, "hivexregedit: cannot open hive '%s': %s\n", hive_path, strerror(errno));
        return 1;
    }

    FILE *fp = fopen(reg_path, "rb");
    if (!fp) {
        fprintf(stderr, "hivexregedit: cannot open regfile '%s': %s\n", reg_path, strerror(errno));
        hivex_close(h);
        return 1;
    }

    hive_node_h cur_node = 0;
    char *line = NULL;
    int first = 1;
    while ((line = read_logical_line(fp)) != NULL) {
        char *p = line;
        if (first && (unsigned char)p[0] == 0xEF && (unsigned char)p[1] == 0xBB && (unsigned char)p[2] == 0xBF) {
            p += 3;
        }
        first = 0;
        p = skip_ws(p);
        if (*p == '\0' || *p == ';' || strncmp(p, "Windows Registry Editor", 23) == 0 || strcmp(p, "REGEDIT4") == 0) {
            free(line);
            continue;
        }
        if (*p == '[') {
            char *end = strrchr(p, ']');
            if (!end) {
                free(line);
                fclose(fp);
                hivex_close(h);
                die("unterminated key section header");
            }
            *end = '\0';
            cur_node = ensure_key_path(h, p + 1);
            free(line);
            continue;
        }
        if (cur_node == 0) {
            free(line);
            fclose(fp);
            hivex_close(h);
            die("value encountered before any [Key] section");
        }
        apply_value_line(h, cur_node, p);
        free(line);
    }
    fclose(fp);

    if (hivex_commit(h, NULL, 0) != 0) {
        fprintf(stderr, "hivexregedit: hivex_commit failed: %s\n", strerror(errno));
        hivex_close(h);
        return 1;
    }
    if (hivex_close(h) != 0) {
        fprintf(stderr, "hivexregedit: hivex_close failed: %s\n", strerror(errno));
        return 1;
    }
    return 0;
}
