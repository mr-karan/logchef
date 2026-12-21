{
  lib,
  stdenvNoCC,
  buildGoModule,
  bun,
  # The last release in CHANGELOG.md plus "+nix". The build metadata keeps
  # the update check off, and leaving out the commit means a commit that
  # touches no server source reuses the build.
  version ?
    let
      lines = lib.splitString "\n" (builtins.readFile ../CHANGELOG.md);
      released = lib.findFirst (m: m != null) null (
        map (builtins.match "## \\[([0-9]+\\.[0-9]+\\.[0-9]+)].*") lines
      );
    in
    "${builtins.head released}+nix",
}:
let
  fs = lib.fileset;
  inherit (stdenvNoCC.hostPlatform) system;

  # Fixed-output hashes. After a change to frontend/bun.lock,
  # frontend/package.json, go.mod or go.sum, `just nix-hashes` writes new
  # values. It computes every target's bun hash on one Linux machine.
  vendorHash = "sha256-e/Vwv8Eb/NfPYRdNbxl0ymrhjH6mmiLyzErWxbSZGxQ=";
  bunTargets = {
    x86_64-linux = {
      os = "linux";
      cpu = "x64";
      hash = "sha256-7UF0fCkn4DSOcp51wQJzheHKeEAniKIkve15PXU31pw=";
    };
    aarch64-linux = {
      os = "linux";
      cpu = "arm64";
      hash = "sha256-n0tEp7MXbnjX28m9sRy8jyBSrzQ78nudCkIRJMmYiF4=";
    };
    aarch64-darwin = {
      os = "darwin";
      cpu = "arm64";
      hash = "sha256-WheQgpqs4+5C3YTUW1Wa93R06BqyrngxswLsQyadL5M=";
    };
  };

  # The frontend's packages with one target's native binaries. The output
  # depends only on the target, so any machine can build any target's.
  bunDepsFor =
    target:
    stdenvNoCC.mkDerivation {
      name = "logchef-ui-deps-${target.os}-${target.cpu}";
      src = fs.toSource {
        root = ../frontend;
        fileset = fs.unions [
          ../frontend/package.json
          ../frontend/bun.lock
        ];
      };
      nativeBuildInputs = [ bun ];
      impureEnvVars = lib.fetchers.proxyImpureEnvVars;
      dontConfigure = true;
      buildPhase = ''
        runHook preBuild
        export HOME=$TMPDIR BUN_INSTALL_CACHE_DIR=$(mktemp -d)
        bun install --frozen-lockfile --ignore-scripts --no-progress \
          --linker=hoisted --backend=copyfile \
          --os=${target.os} --cpu=${target.cpu}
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
      outputHash = target.hash;
    };
  bunDeps = lib.mapAttrs (_: bunDepsFor) bunTargets;

  ui = stdenvNoCC.mkDerivation {
    name = "logchef-ui";
    src = fs.toSource {
      root = ../frontend;
      fileset = ../frontend;
    };
    nativeBuildInputs = [ bun ];
    dontConfigure = true;
    buildPhase = ''
      runHook preBuild
      export HOME=$TMPDIR
      cp -R --reflink=auto ${bunDeps.${system}} node_modules
      chmod -R u+w node_modules
      bun node_modules/vite/bin/vite.js build --outDir "$out" --emptyOutDir
      runHook postBuild
    '';
    dontInstall = true;
    dontFixup = true;
  };
in
buildGoModule {
  pname = "logchef";
  inherit version vendorHash;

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

  # Download whole modules rather than vendor the imported packages, so the
  # hash follows go.mod and go.sum alone, not the imports in .go files.
  proxyVendor = true;
  overrideModAttrs = _: {
    src = fs.toSource {
      root = ../.;
      fileset = fs.unions [
        ../go.mod
        ../go.sum
      ];
    };
  };

  subPackages = [ "cmd/server" ];
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X main.buildString=v${version}"
    "-X main.versionString=v${version}"
  ];

  # preConfigure, unlike preBuild, stays out of the module download.
  preConfigure = ''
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
    platforms = lib.attrNames bunTargets;
  };
}
