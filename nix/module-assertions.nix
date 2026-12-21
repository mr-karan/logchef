# Evaluates services.logchef with secrets in the wrong places and checks that
# each one fails an assertion, and that a clean config passes them all.
{
  pkgs,
  nixpkgs,
  module,
}:
let
  inherit (pkgs) lib;

  failedAssertions =
    logchef:
    let
      system = nixpkgs.lib.nixosSystem {
        inherit (pkgs.stdenv.hostPlatform) system;
        modules = [
          module
          {
            services.logchef = logchef // {
              enable = true;
            };
            boot.isContainer = true;
            system.stateVersion = lib.trivial.release;
          }
        ];
      };
    in
    map (a: a.message) (lib.filter (a: !a.assertion) system.config.assertions);

  rejected = failedAssertions {
    settings = {
      auth.api_token_secret = "inline";
      postgres.dsn = "postgres://logchef:hunter2@db/logchef";
      provisioning.sources = [ { connection.password = "inline"; } ];
    };
    environmentFile = "${pkgs.writeText "logchef.env" ""}";
    credentialFiles.lowercase = "/run/secrets/x";
  };

  accepted = failedAssertions {
    settings = {
      auth.api_token_secret = "";
      postgres.dsn = "postgres:///logchef?host=/run/postgresql&user=logchef";
      provisioning.sources = [ { secret_ref = "LOGCHEF_CH_PASSWORD"; } ];
    };
    environmentFile = "/run/secrets/logchef.env";
    credentialFiles.LOGCHEF_AUTH__API_TOKEN_SECRET = "/run/secrets/token";
  };

  expect = [
    "auth.api_token_secret"
    "postgres.dsn"
    "provisioning.sources.0.connection.password"
    "environmentFile must not be in the Nix store"
    "keys must be LOGCHEF_* variable names"
  ];
  missing = lib.filter (needle: !lib.any (lib.hasInfix needle) rejected) expect;
in
assert lib.assertMsg (missing == [ ]) "assertions did not fire for: ${toString missing}";
assert lib.assertMsg (accepted == [ ]) "a clean config failed: ${toString accepted}";
pkgs.runCommand "logchef-module-assertions" { } "touch $out"
