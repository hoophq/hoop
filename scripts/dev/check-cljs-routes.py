#!/usr/bin/env python3
"""Fails when CLJS code names a bidi route that webapp/src/webapp/routes.cljs
does not define. bidi/path-for returns nil for an unknown handler, so a stale
name gives a link with no href or a navigation to "": nothing else fails.

Checked: `(url-for :x ...)`, `[:navigate :x ...]`, and the map keys
`:navigate`, `:route-list` and `:route-create` with a keyword value. A name
computed at run time is not checked.

Usage: scripts/dev/check-cljs-routes.py [webapp/src]   (from the repo root)
"""

import os
import re
import sys

TOKEN = re.compile(r'"(?:\\.|[^"\\])*"|;[^\n]*|#_|[\[\]{}()]|[^\s\[\]{}()",;]+')
OPEN = {"[": "]", "(": ")", "{": "}"}
PREFIXES = {"@", "#", "'", "`", "~", "~@", "#js", "#?", "#?@"}
MAP_KEYS = {":navigate", ":route-list", ":route-create"}


class Atom(str):
    pos = 0


class Map(list):
    pass


def tokens(text):
    out = []
    for m in TOKEN.finditer(text):
        if not m.group().startswith(";"):
            atom = Atom(m.group())
            atom.pos = m.start()
            out.append(atom)
    return out


def read_form(toks, i):
    """One form from toks[i]: (value, next index), or (None, i) at a closer.
    Vectors and lists are lists, a map is a Map of [k, v, ...], #_ forms are
    dropped and reader prefixes attach to the form after them."""
    tok = toks[i]
    if tok == "#_":
        _, i = read_form(toks, i + 1)
        return read_form(toks, i)
    if tok == "^":
        _, i = read_form(toks, i + 1)
        return read_form(toks, i)
    if tok.startswith("^"):
        return read_form(toks, i + 1)
    if tok in PREFIXES:
        return read_form(toks, i + 1)
    if tok in OPEN:
        items, i = (Map() if tok == "{" else []), i + 1
        while toks[i] != OPEN[tok]:
            item, i = read_form(toks, i)
            if item is not None:
                items.append(item)
        return items, i + 1
    if tok in (")", "]", "}"):
        return None, i
    return tok, i + 1


def read_all(text):
    toks, forms, i = tokens(text), [], 0
    while i < len(toks):
        form, i = read_form(toks, i)
        if form is not None:
            forms.append(form)
    return forms


def keyword(node):
    return isinstance(node, Atom) and node.startswith(":") and len(node) > 1


def walk(node, refs):
    if isinstance(node, Map):
        for k in range(0, len(node) - 1, 2):
            if isinstance(node[k], Atom) and node[k] in MAP_KEYS and keyword(node[k + 1]):
                refs.append(node[k + 1])
    elif isinstance(node, list) and len(node) > 1:
        head = node[0]
        if isinstance(head, Atom) and (head == "url-for" or head.endswith("/url-for") or head == ":navigate"):
            if keyword(node[1]):
                refs.append(node[1])
    if isinstance(node, list):
        for child in node:
            walk(child, refs)


def handlers(matched, found):
    """Adds the handler keywords of a bidi `matched` value to found."""
    if isinstance(matched, Map):
        for k in range(1, len(matched), 2):
            handlers(matched[k], found)
    elif isinstance(matched, list):
        for pair in matched:
            if isinstance(pair, list) and len(pair) == 2:
                handlers(pair[1], found)
    elif keyword(matched):
        found.add(str(matched[1:]))


def defined_routes(routes_file):
    with open(routes_file, encoding="utf-8") as f:
        forms = read_all(f.read())
    for form in forms:
        if isinstance(form, list) and form[:2] == ["def", "routes"]:
            tree = form[2]
            if isinstance(tree, list) and tree and tree[0] == "atom":
                tree = tree[1]
            found = set()
            handlers(tree[1], found)
            return found
    sys.exit(f"{routes_file}: no (def routes ...) form")


def references(src):
    for root, _, files in os.walk(src):
        for name in sorted(files):
            if name.endswith((".cljs", ".cljc")):
                path = os.path.join(root, name)
                with open(path, encoding="utf-8") as f:
                    text = f.read()
                refs = []
                for form in read_all(text):
                    walk(form, refs)
                for ref in refs:
                    yield path, text.count("\n", 0, ref.pos) + 1, str(ref[1:])


def main():
    src = sys.argv[1] if len(sys.argv) > 1 else "webapp/src"
    known = defined_routes(os.path.join(src, "webapp", "routes.cljs"))
    missing = [f"{path}:{line}: no bidi route :{name}"
               for path, line, name in references(src) if name not in known]
    if missing:
        print("\n".join(missing))
        print(f"{len(missing)} reference(s) to a route that routes.cljs does not define.")
        sys.exit(1)
    print(f"ok: every route reference names one of {len(known)} bidi routes")


if __name__ == "__main__":
    main()
