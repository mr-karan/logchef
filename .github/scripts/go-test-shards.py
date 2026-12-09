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
    core = {f"{module}/internal/{name}" for name in ("core", "provisioning")}
    stores = {f"{module}/internal/store/{name}" for name in ("sqlite", "postgres")}
    remaining = packages.keys() - {server} - core - stores

    full_suite = {server} | core | stores | remaining
    if full_suite != packages.keys() or len(full_suite) != 1 + len(core) + len(stores) + len(remaining):
        raise SystemExit("Go package shards must cover every package exactly once")

    if shard != "postgres":
        return {"core": core, "stores": stores, "packages": remaining}[shard]

    helper = f"{module}/internal/store/postgres/postgrestest"
    postgres = {helper, f"{module}/internal/store/storetest"}
    template = '{{if .ForTest}}{{.ForTest}} {{join .Deps " "}}{{end}}'
    for row in output("go", "list", "-race", "-test", "-deps", "-f", template, "./..."):
        fields = row.split()
        if fields and helper in fields[1:]:
            postgres.add(fields[0])

    # Also include callers that open a Postgres connection directly.
    dsn_files = output("git", "grep", "-lF", "LOGCHEF_TEST_POSTGRES_DSN", "--", "*.go")
    dsn_dirs = {Path(name).resolve().parent for name in dsn_files}
    postgres.update(name for name, path in packages.items() if Path(path) in dsn_dirs)
    if not postgres <= packages.keys() or server not in postgres:
        raise SystemExit("Update the Postgres matrix to match the discovered packages")

    return postgres - {server}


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
    packages.add_argument("shard", choices=("core", "stores", "packages", "postgres"))
    server = commands.add_parser("server")
    server.add_argument("binary")
    server.add_argument("shard", type=int, choices=(0, 1))
    args = parser.parse_args()

    if args.command == "server":
        print(server_pattern(args.binary, args.shard))
    else:
        print("\n".join(sorted(shard_packages(args.shard))))


if __name__ == "__main__":
    main()
