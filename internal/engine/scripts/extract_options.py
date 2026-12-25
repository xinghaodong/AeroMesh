"""Extract argparse option definitions directly from ODX modules.config as JSON."""

import argparse
import json
import sys


def main() -> int:
    if len(sys.argv) < 2:
        print("usage: extract_options.py <odx_dir>", file=sys.stderr)
        return 2

    sys.path.insert(0, sys.argv[1])
    from modules import config

    captured = []
    orig_add = argparse.ArgumentParser.add_argument
    orig_parse = argparse.ArgumentParser.parse_args

    class _Done(Exception):
        pass

    def _patched_add(self, *args, **kwargs):
        captured.append((args, dict(kwargs)))
        return orig_add(self, *args, **kwargs)

    def _patched_parse(self, *args, **kwargs):
        raise _Done()

    argparse.ArgumentParser.add_argument = _patched_add
    argparse.ArgumentParser.parse_args = _patched_parse
    try:
        config.config(["--project-path", ".", "probe"])
    except _Done:
        pass
    finally:
        argparse.ArgumentParser.add_argument = orig_add
        argparse.ArgumentParser.parse_args = orig_parse

    out = []
    skip = {"-h", "--help", "name"}
    for args_tuple, kw in captured:
        if not args_tuple:
            continue
        # Handle both ('--end-with', '-e') and ('-e', '--end-with') flag orders.
        long_flags = [str(a) for a in args_tuple if str(a).startswith("--") and str(a) not in skip]
        if not long_flags:
            continue
        flag = long_flags[0]
        name = flag.lstrip("-")
        action = kw.get("action")
        action_name = getattr(action, "__name__", "") if action is not None else ""
        opt_type = kw.get("type")
        choices = kw.get("choices")
        default = kw.get("default")
        metavar = str(kw.get("metavar") or "")
        help_text = str(kw.get("help") or "")

        if action_name == "StoreTrue" or action == "store_true" or isinstance(default, bool):
            typ = "bool"
            domain = ""
        elif choices:
            typ = "enum"
            domain = [str(c) for c in choices]
        elif opt_type is int:
            typ = "int"
            domain = metavar or "integer"
        elif opt_type is float:
            typ = "float"
            domain = metavar or "float"
        else:
            typ = "string"
            domain = metavar or "string"

        out.append({
            "name": name,
            "type": typ,
            "value": "" if default is None else default,
            "domain": domain,
            "help": help_text,
        })

    print(json.dumps(out, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
