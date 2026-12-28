// The whole interface between the calltrail binary and a language parser.
// A parser is tree-sitter plus one grammar plus this file, compiled to one
// WebAssembly module. It imports nothing that reaches the machine: the host
// writes source text into memory, calls cw_parse, and reads back a flat tree.
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include "tree_sitter/api.h"

#define EXPORT(name) __attribute__((export_name(name)))

const TSLanguage *CW_LANGUAGE(void);

typedef struct {
  uint16_t symbol;
  uint16_t field;
  uint32_t start;
  uint32_t end;
  uint32_t next; // index of the node after this subtree; top 2 bits are flags
} Node;

#define FLAG_NAMED 0x80000000u
#define FLAG_ERROR 0x40000000u

static Node *nodes;
static uint32_t node_count, node_capacity;

EXPORT("cw_alloc") void *cw_alloc(uint32_t size) { return malloc(size ? size : 1); }
EXPORT("cw_free") void cw_free(void *p) { free(p); }
EXPORT("cw_abi") uint32_t cw_abi(void) { return 1; }
EXPORT("cw_node_count") uint32_t cw_node_count(void) { return node_count; }
EXPORT("cw_symbol_count") uint32_t cw_symbol_count(void) { return ts_language_symbol_count(CW_LANGUAGE()); }
EXPORT("cw_symbol_name") const char *cw_symbol_name(uint32_t i) { return ts_language_symbol_name(CW_LANGUAGE(), (TSSymbol)i); }
EXPORT("cw_field_count") uint32_t cw_field_count(void) { return ts_language_field_count(CW_LANGUAGE()); }
EXPORT("cw_field_name") const char *cw_field_name(uint32_t i) { return ts_language_field_name_for_id(CW_LANGUAGE(), (TSFieldId)i); }

static uint32_t push(TSTreeCursor *cursor) {
  if (node_count == node_capacity) {
    node_capacity = node_capacity ? node_capacity * 2 : 4096;
    Node *grown = realloc(nodes, node_capacity * sizeof(Node));
    if (!grown) abort();
    nodes = grown;
  }
  TSNode n = ts_tree_cursor_current_node(cursor);
  Node *out = &nodes[node_count];
  out->symbol = ts_node_symbol(n);
  out->field = ts_tree_cursor_current_field_id(cursor);
  out->start = ts_node_start_byte(n);
  out->end = ts_node_end_byte(n);
  out->next = (ts_node_is_named(n) ? FLAG_NAMED : 0) |
              ((ts_node_is_error(n) || ts_node_is_missing(n)) ? FLAG_ERROR : 0);
  return node_count++;
}

// Returns the address of cw_node_count() nodes in source order, or 0.
EXPORT("cw_parse") Node *cw_parse(const char *source, uint32_t length) {
  node_count = 0;
  TSParser *parser = ts_parser_new();
  if (!ts_parser_set_language(parser, CW_LANGUAGE())) {
    ts_parser_delete(parser);
    return 0;
  }
  TSTree *tree = ts_parser_parse_string(parser, NULL, source, length);
  ts_parser_delete(parser);
  if (!tree) return 0;

  TSTreeCursor cursor = ts_tree_cursor_new(ts_tree_root_node(tree));
  uint32_t *stack = NULL, depth = 0, capacity = 0;
  for (;;) {
    if (depth == capacity) {
      capacity = capacity ? capacity * 2 : 256;
      uint32_t *grown = realloc(stack, capacity * sizeof(uint32_t));
      if (!grown) abort();
      stack = grown;
    }
    stack[depth] = push(&cursor);
    if (ts_tree_cursor_goto_first_child(&cursor)) { depth++; continue; }
    for (;;) {
      nodes[stack[depth]].next |= node_count;
      if (ts_tree_cursor_goto_next_sibling(&cursor)) break;
      if (depth == 0 || !ts_tree_cursor_goto_parent(&cursor)) goto done;
      depth--;
    }
  }
done:
  free(stack);
  ts_tree_cursor_delete(&cursor);
  ts_tree_delete(tree);
  return nodes;
}
