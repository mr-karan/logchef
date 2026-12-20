{
  lib,
  stdenv,
  rustPlatform,
  pkg-config,
  aws-lc,
  installShellFiles,
}:
let
  src = lib.fileset.toSource {
    root = ../cli;
    fileset = lib.fileset.unions [
      ../cli/Cargo.toml
      ../cli/Cargo.lock
      ../cli/crates
    ];
  };
in
rustPlatform.buildRustPackage {
  pname = "logchef-cli";
  inherit ((lib.importTOML ../cli/Cargo.toml).workspace.package) version;
  inherit src;

  cargoLock.lockFile = ../cli/Cargo.lock;
  cargoBuildFlags = [ "--package=logchef-cli" ];

  # The nixpkgs cargo hook links aws-lc-sys against the system AWS-LC.
  nativeBuildInputs = [
    pkg-config
    installShellFiles
  ];
  buildInputs = [ aws-lc ];

  # The tests start local OAuth and HTTP servers; CI runs them with `just check-cli`.
  doCheck = false;

  postInstall = lib.optionalString (stdenv.buildPlatform.canExecute stdenv.hostPlatform) ''
    installShellCompletion --cmd logchef \
      --bash <($out/bin/logchef completions bash) \
      --fish <($out/bin/logchef completions fish) \
      --zsh <($out/bin/logchef completions zsh)
  '';

  meta = {
    description = "Query Logchef log sources from the terminal";
    homepage = "https://logchef.app";
    license = lib.licenses.agpl3Only;
    mainProgram = "logchef";
  };
}
