# Boots services.logchef twice: with SQLite, where it signs in, creates an API
# token and runs the CLI, and with Postgres over the local socket. Secrets
# arrive through environmentFile and credentialFiles.
{
  pkgs,
  module,
  logchef-cli,
}:
let
  email = "admin@example.com";
  password = "vm-test-password";

  logchef = extraSettings: {
    imports = [ module ];

    services.logchef = {
      enable = true;
      settings = {
        server.secure_cookie = false;
        auth.admin_emails = [ email ];
        auth.local = {
          enabled = true;
          admin_email = email;
        };
      }
      // extraSettings;
      # One secret through each mechanism.
      environmentFile = "/run/logchef-secrets/logchef.env";
      credentialFiles.LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD = "/run/logchef-secrets/logchef-admin-password";
    };

    # Written at boot, outside the Nix store, readable by root only.
    systemd.tmpfiles.rules = [
      "d /run/logchef-secrets 0750 root root -"
      "f+ /run/logchef-secrets/logchef.env 0600 root root - LOGCHEF_AUTH__API_TOKEN_SECRET=vm-test-secret-0123456789abcdef0123456789"
      "f+ /run/logchef-secrets/logchef-admin-password 0600 root root - ${password}"
    ];

    environment.systemPackages = [
      logchef-cli
      pkgs.curl
      pkgs.jq
    ];
  };
in
pkgs.testers.runNixOSTest {
  name = "logchef";

  nodes.sqlite = logchef { };

  nodes.postgres = {
    imports = [
      (logchef {
        database.driver = "postgres";
        postgres.dsn = "postgres:///logchef?host=/run/postgresql&user=logchef";
      })
    ];
    services.postgresql = {
      enable = true;
      ensureDatabases = [ "logchef" ];
      ensureUsers = [
        {
          name = "logchef";
          ensureDBOwnership = true;
        }
      ];
    };
  };

  testScript = ''
    base = "http://127.0.0.1:8125"
    login = (
      "curl -fsS -c /tmp/jar -H 'Content-Type: application/json' "
      f"-d '{{\"email\":\"${email}\",\"password\":\"${password}\"}}' "
      f"{base}/api/v1/auth/local/login"
    )

    start_all()

    with subtest("SQLite: the service starts and serves the UI"):
      sqlite.wait_for_unit("logchef.service")
      sqlite.wait_for_open_port(8125)
      sqlite.succeed(f"curl -fsS {base}/api/v1/health")
      sqlite.succeed(f"curl -fsS {base}/ | grep -q '<div id=\"app\"'")
      sqlite.succeed("test -f /var/lib/logchef/logchef.db")

    with subtest("SQLite: the CLI authenticates with an API token"):
      sqlite.succeed(login)
      token = sqlite.succeed(
        f"curl -fsS -b /tmp/jar -H 'Origin: {base}' -H 'Content-Type: application/json' "
        f"-d '{{\"name\":\"vm-test\",\"scopes\":[\"profile:read\",\"teams:read\"]}}' "
        f"{base}/api/v1/me/tokens | jq -er .data.token"
      ).strip()
      cli = f"LOGCHEF_SERVER_URL={base} LOGCHEF_AUTH_TOKEN={token} logchef whoami"
      whoami = sqlite.succeed(cli)
      assert "${email}" in whoami, whoami

    with subtest("SQLite: the database survives a restart"):
      sqlite.systemctl("restart logchef.service")
      sqlite.wait_for_open_port(8125)
      sqlite.succeed(cli)

    with subtest("Postgres: the service signs in over the socket"):
      postgres.wait_for_unit("logchef.service")
      postgres.wait_for_open_port(8125)
      postgres.succeed(login)
      postgres.succeed(
        "sudo -u postgres psql -d logchef -tAc 'select count(*) from users' | grep -qx 1"
      )
  '';
}
