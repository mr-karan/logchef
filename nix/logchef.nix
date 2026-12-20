{
  lib,
  stdenvNoCC,
  buildGoModule,
  go_1_27,
  bun,
  version,
}:
let
  fs = lib.fileset;

  # Fixed-output hashes. After a change to frontend/bun.lock, frontend/package.json
  # or go.sum, `just nix-hashes` writes the new values. The Nix workflow fails
  # until they match.
  bunDepsHash = "sha256-MJGK5yoYjqoRLOXtIXg+zccYl9l5VV+Q+NDqqedREr0=";
  vendorHash = "sha256-ACrZpXx90neRMigHMZKslzSmQeGMwVpHo9z1VPDRTXA=";

  # Every platform's optional packages, so one hash serves every system. The
  # fixed-output names leave out the version, which carries the commit, so a
  # new commit reuses the fetched dependencies.
  bunDeps = stdenvNoCC.mkDerivation {
    name = "logchef-ui-deps";
    src = fs.toSource {
      root = ../frontend;
      fileset = fs.unions [
        ../frontend/package.json
        ../frontend/bun.lock
      ];
    };
    nativeBuildInputs = [ bun ];
    dontConfigure = true;
    buildPhase = ''
      runHook preBuild
      export HOME=$TMPDIR
      bun install --frozen-lockfile --ignore-scripts --no-progress \
        --backend=copyfile --os='*' --cpu='*'
      # Keep the native packages for linux-x64, linux-arm64 and darwin-arm64,
      # and drop the linter and the native type checker, which the build skips.
      drop='(^|[-/])(win32|freebsd|openbsd|netbsd|android|sunos|aix|openharmony|wasm32|wasi|ppc64|s390x|riscv64|loong64|ia32|musl|darwin-x64|linux-arm($|-gnueabihf|-musleabihf))|^@oxlint/|^oxlint$|^@typescript-native-bridge/'
      while read -r modules; do
        for dir in "$modules"/* "$modules"/@*/*; do
          if [[ -d $dir && ''${dir#"$modules"/} =~ $drop ]]; then
            rm -rf "$dir"
          fi
        done
      done < <(find node_modules -depth -type d -name node_modules)
      runHook postBuild
    '';
    installPhase = ''
      runHook preInstall
      cp -R node_modules $out
      runHook postInstall
    '';
    dontFixup = true;
    outputHashMode = "recursive";
    outputHashAlgo = "sha256";
    outputHash = bunDepsHash;
  };

  ui = stdenvNoCC.mkDerivation {
    name = "logchef-ui";
    src = fs.toSource {
      root = ../.;
      fileset = fs.unions [
        ../frontend
        ../cmd/server/ui
      ];
    };
    nativeBuildInputs = [ bun ];
    dontConfigure = true;
    buildPhase = ''
      runHook preBuild
      export HOME=$TMPDIR
      cd frontend
      cp -R ${bunDeps} node_modules
      chmod -R u+w node_modules
      # Vite writes to ../cmd/server/ui, where the Go build embeds it.
      bun node_modules/vite/bin/vite.js build
      runHook postBuild
    '';
    installPhase = ''
      runHook preInstall
      cp -R ../cmd/server/ui $out
      runHook postInstall
    '';
    dontFixup = true;
  };
in
(buildGoModule.override { go = go_1_27; }) {
  pname = "logchef";
  inherit version vendorHash;
  overrideModAttrs = _: {
    name = "logchef-go-modules";
    # Vendoring needs only go.mod and go.sum, not the UI.
    preBuild = "";
  };

  src = fs.toSource {
    root = ../.;
    fileset = fs.unions [
      ../go.mod
      ../go.sum
      ../cmd
      ../internal
      ../pkg
    ];
  };

  subPackages = [ "cmd/server" ];
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X main.buildString=v${version}"
    "-X main.versionString=v${version}"
  ];

  preBuild = ''
    cp -R ${ui}/. cmd/server/ui/
  '';
  postInstall = ''
    mv $out/bin/server $out/bin/logchef
  '';

  # CI runs the Go tests with `just check`.
  doCheck = false;

  passthru = { inherit bunDeps ui; };

  meta = {
    description = "Log analytics for ClickHouse, VictoriaLogs and Grafana Loki";
    homepage = "https://logchef.app";
    license = lib.licenses.agpl3Only;
    mainProgram = "logchef";
    platforms = lib.platforms.linux ++ lib.platforms.darwin;
  };
}
