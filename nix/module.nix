{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.logchef;
  settingsFormat = pkgs.formats.toml { };
  configFile = settingsFormat.generate "logchef.toml" cfg.settings;
  stateDir = "/var/lib/logchef";
in
{
  options.services.logchef = {
    enable = lib.mkEnableOption "Logchef, a log analytics server for ClickHouse, VictoriaLogs and Grafana Loki";

    package = lib.mkPackageOption pkgs "logchef" { };

    settings = lib.mkOption {
      description = ''
        Logchef configuration, written to a TOML file. See
        <https://logchef.app/getting-started/configuration/> for every key,
        including inline `provisioning` of teams and sources.

        The file lands in the world-readable Nix store. Put secrets in
        {option}`services.logchef.environmentFile` as `LOGCHEF_*` variables
        instead, and reference source credentials with `secret_ref`.
      '';
      default = { };
      example = lib.literalExpression ''
        {
          auth.admin_emails = [ "admin@example.com" ];
          auth.local = {
            enabled = true;
            admin_email = "admin@example.com";
          };
        }
      '';
      type = lib.types.submodule {
        freeformType = settingsFormat.type;
        options = {
          server.host = lib.mkOption {
            type = lib.types.str;
            default = "127.0.0.1";
            description = "Address the HTTP server listens on.";
          };
          server.port = lib.mkOption {
            type = lib.types.port;
            default = 8125;
            description = "Port the HTTP server listens on.";
          };
          server.check_updates = lib.mkOption {
            type = lib.types.bool;
            default = false;
            description = ''
              Check updates.logchef.app for a new release. Off by default
              because Nix manages the version.
            '';
          };
          database.driver = lib.mkOption {
            type = lib.types.enum [
              "sqlite"
              "postgres"
            ];
            default = "sqlite";
            description = "Where Logchef stores its metadata.";
          };
          sqlite.path = lib.mkOption {
            type = lib.types.str;
            default = "${stateDir}/logchef.db";
            description = "SQLite database file, used when `database.driver` is `sqlite`.";
          };
        };
      };
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.path;
      default = null;
      example = "/run/secrets/logchef.env";
      description = ''
        File of `LOGCHEF_*` environment variables, read by systemd. Use it for
        secrets such as `LOGCHEF_AUTH__API_TOKEN_SECRET`,
        `LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD`, `LOGCHEF_OIDC__CLIENT_SECRET`
        and the variables that provisioned sources name in `secret_ref`.
        A variable overrides the same key in {option}`services.logchef.settings`.
      '';
    };

    openFirewall = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Open {option}`services.logchef.settings.server.port` in the firewall.";
    };
  };

  config = lib.mkIf cfg.enable {
    networking.firewall.allowedTCPPorts = lib.mkIf cfg.openFirewall [ cfg.settings.server.port ];

    systemd.services.logchef = {
      description = "Logchef log analytics";
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      after = [
        "network-online.target"
      ]
      ++ lib.optional config.services.postgresql.enable "postgresql.service"
      ++ lib.optional config.services.clickhouse.enable "clickhouse.service";

      serviceConfig = {
        ExecStart = "${lib.getExe cfg.package} -config ${configFile}";
        EnvironmentFile = lib.optional (cfg.environmentFile != null) cfg.environmentFile;
        Restart = "on-failure";
        RestartSec = 5;

        DynamicUser = true;
        StateDirectory = "logchef";
        StateDirectoryMode = "0700";
        WorkingDirectory = stateDir;
        UMask = "0077";

        AmbientCapabilities = lib.optional (cfg.settings.server.port < 1024) "CAP_NET_BIND_SERVICE";
        CapabilityBoundingSet = lib.optional (cfg.settings.server.port < 1024) "CAP_NET_BIND_SERVICE";
        DevicePolicy = "closed";
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        NoNewPrivileges = true;
        PrivateDevices = true;
        PrivateTmp = true;
        PrivateUsers = cfg.settings.server.port >= 1024;
        ProcSubset = "pid";
        ProtectClock = true;
        ProtectControlGroups = true;
        ProtectHome = true;
        ProtectHostname = true;
        ProtectKernelLogs = true;
        ProtectKernelModules = true;
        ProtectKernelTunables = true;
        ProtectProc = "invisible";
        ProtectSystem = "strict";
        RemoveIPC = true;
        RestrictAddressFamilies = [
          "AF_INET"
          "AF_INET6"
          "AF_UNIX"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [
          "@system-service"
          "~@privileged"
          "~@resources"
        ];
      };
    };
  };

}
