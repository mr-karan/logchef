#!/usr/bin/env python3
import argparse
from collections import Counter
from pathlib import Path
import re
import subprocess


def output(*command):
    return subprocess.check_output(command, text=True).splitlines()


def shard_packages(shard):
    packages = dict(
        row.split("\t", 1)
        for row in output("go", "list", "-race", "-f", "{{.ImportPath}}\t{{.Dir}}", "./...")
    )
    module = output("go", "list", "-m")[0]
    server = f"{module}/internal/server"
    # The slowest packages outside the other shards, to even out the two package jobs.
    core = {f"{module}/internal/{name}" for name in ("core", "provisioning", "store/storetest", "victorialogs")}
    stores = {f"{module}/internal/store/{name}" for name in ("sqlite", "postgres")}
    remaining = packages.keys() - {server} - core - stores

    full_suite = {server} | core | stores | remaining
    if full_suite != packages.keys() or len(full_suite) != 1 + len(core) + len(stores) + len(remaining):
        raise SystemExit("Go package shards must cover every package exactly once")

    return {"core": core, "stores": stores, "packages": remaining}[shard]


# What a test reads, directly or through a helper, when it needs a live backend.
BACKENDS = {
    "clickhouse": r"LOGCHEF_TEST_CLICKHOUSE_ADDR",
    "loki": r"LOGCHEF_TEST_LOKI_URL",
    "postgres": r"LOGCHEF_TEST_POSTGRES_DSN|postgrestest\.DSN\(",
    "victorialogs": r"LOGCHEF_TEST_VICTORIALOGS_URL",
}


def backend_tests(directory, marker):
    """Tests in one package that reach marker, following calls between its test files."""
    funcs = {}
    for path in sorted(directory.glob("*_test.go")):
        for block in re.split(r"(?m)^(?=func )", path.read_text())[1:]:
            # A method counts under its receiver type: tests get one through a value of it.
            receiver, name = re.match(r"func (?:\(\w* ?\*?(\w+)[^)]*\) )?(\w+)", block).groups()
            funcs[receiver or name] = funcs.get(receiver or name, "") + block.split("{", 1)[-1]
    found = {name for name, body in funcs.items() if re.search(marker, body)}
    while found:
        call = re.compile(rf"\b(?:{'|'.join(found)})\b")
        callers = {name for name, body in funcs.items() if name not in found and call.search(body)}
        if not callers:
            break
        found |= callers
    return {name for name in found if re.match(r"(Test|Fuzz)", name)}


def backend_args(backend):
    """go test arguments that run every test needing the backend and nothing else."""
    tests, packages = set(), []
    for directory in sorted({Path(name).parent for name in output("git", "ls-files", "*_test.go")}):
        if found := backend_tests(directory, BACKENDS[backend]):
            tests |= found
            packages.append(f"./{directory}")
    if not tests:
        raise SystemExit(f"No test needs {backend}")
    return ["-run", f"^({'|'.join(sorted(tests))})$", *packages]


def server_pattern(binary, shard):
    def list_tests(pattern):
        return output(binary, "-test.list", pattern)

    tests = sorted(list_tests("^(Test|Fuzz|Example)"))
    groups = (tests[::2], tests[1::2])
    if not all(groups) or len(tests) != len(set(tests)):
        raise SystemExit("Server test names must be unique and both shards must contain tests")

    patterns = ["^(" + "|".join(map(re.escape, group)) + ")$" for group in groups]
    selected = Counter(test for pattern in patterns for test in list_tests(pattern))
    if selected != Counter(tests):
        raise SystemExit("Server test shards must select every top-level test exactly once")
    return patterns[shard]


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    packages = commands.add_parser("packages")
    packages.add_argument("shard", choices=("core", "stores", "packages"))
    backend = commands.add_parser("backend")
    backend.add_argument("backend", choices=BACKENDS)
    server = commands.add_parser("server")
    server.add_argument("binary")
    server.add_argument("shard", type=int, choices=(0, 1))
    args = parser.parse_args()

    if args.command == "server":
        print(server_pattern(args.binary, args.shard))
    elif args.command == "backend":
        print("\n".join(backend_args(args.backend)))
    else:
        print("\n".join(sorted(shard_packages(args.shard))))


if __name__ == "__main__":
    main()
