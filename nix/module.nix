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

  # Keys that hold a secret anywhere in the config, provisioned sources
  # included. An empty value is a placeholder and passes.
  secretKeys = [
    "admin_password"
    "api_key"
    "api_token_secret"
    "client_secret"
    "password"
    "provisioning_token"
    "token"
  ];
  isSecret =
    name: value:
    (lib.elem name secretKeys && value != "" && value != null)
    || (
      name == "dsn"
      && lib.isString value
      && (
        builtins.match ".*://[^/@]*:[^/@]*@.*" value != null || builtins.match ".*password=.*" value != null
      )
    );
  findSecrets =
    path: value:
    if lib.isAttrs value then
      lib.concatLists (
        lib.mapAttrsToList (
          name: child:
          if isSecret name child then [ (path ++ [ name ]) ] else findSecrets (path ++ [ name ]) child
        ) value
      )
    else if lib.isList value then
      lib.concatLists (lib.imap0 (i: findSecrets (path ++ [ (toString i) ])) value)
    else
      [ ];
  secretsInSettings = map (lib.concatStringsSep ".") (findSecrets [ ] cfg.settings);

  localBackends = [
    "postgresql"
    "clickhouse"
    "victorialogs"
    "loki"
  ];

  inStore = path: lib.hasPrefix builtins.storeDir (toString path);
  credentialNames = lib.attrNames cfg.credentialFiles;

  # Reads each credential into its variable, then starts the server.
  start = pkgs.writeShellScript "logchef-start" ''
    set -euo pipefail
    ${lib.concatMapStrings (name: ''
      ${name}="$(< "$CREDENTIALS_DIRECTORY/${name}")"
      export ${name}
    '') credentialNames}
    exec ${lib.getExe cfg.package} -config ${configFile}
  '';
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

        The file lands in the world-readable Nix store, so the module rejects
        secret values here, such as `auth.api_token_secret` or a source
        `password`. Pass them in {option}`services.logchef.credentialFiles`
        or {option}`services.logchef.environmentFile` as `LOGCHEF_*`
        variables, and reference source credentials with `secret_ref`.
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

    credentialFiles = lib.mkOption {
      type = lib.types.attrsOf lib.types.str;
      default = { };
      example = {
        LOGCHEF_AUTH__API_TOKEN_SECRET = "/run/secrets/logchef-api-token-secret";
        LOGCHEF_AUTH__LOCAL__ADMIN_PASSWORD = "/run/secrets/logchef-admin-password";
      };
      description = ''
        Files whose contents become `LOGCHEF_*` environment variables, keyed by
        variable name. systemd loads each with `LoadCredential`, so the file
        can stay readable by root only. A variable overrides the same key in
        {option}`services.logchef.settings`.
      '';
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "/run/secrets/logchef.env";
      description = ''
        File of `LOGCHEF_*` environment variables, read by systemd. It must
        not be in the Nix store. Use it for secrets such as
        `LOGCHEF_AUTH__API_TOKEN_SECRET`,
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
    assertions = [
      {
        assertion = secretsInSettings == [ ];
        message = ''
          services.logchef.settings holds secrets, which would land in the
          world-readable Nix store: ${lib.concatStringsSep ", " secretsInSettings}.
          Pass them in services.logchef.credentialFiles or environmentFile as
          LOGCHEF_* variables, and use secret_ref for provisioned sources.
        '';
      }
      {
        assertion = cfg.environmentFile == null || !inStore cfg.environmentFile;
        message = "services.logchef.environmentFile must not be in the Nix store.";
      }
      {
        assertion = !lib.any inStore (lib.attrValues cfg.credentialFiles);
        message = "services.logchef.credentialFiles must not point into the Nix store.";
      }
      {
        assertion = lib.all (name: builtins.match "LOGCHEF_[A-Z0-9_]+" name != null) credentialNames;
        message = "services.logchef.credentialFiles keys must be LOGCHEF_* variable names.";
      }
    ];

    networking.firewall.allowedTCPPorts = lib.mkIf cfg.openFirewall [ cfg.settings.server.port ];

    systemd.services.logchef = {
      description = "Logchef log analytics";
      documentation = [ "https://logchef.app/getting-started/nix/" ];
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      after = [
        "network-online.target"
      ]
      # Local backends, looked up by path so releases without a module still evaluate.
      ++ lib.concatMap (
        name: lib.optional (lib.attrByPath [ name "enable" ] false config.services) "${name}.service"
      ) localBackends;

      serviceConfig = {
        ExecStart = start;
        EnvironmentFile = lib.optional (cfg.environmentFile != null) cfg.environmentFile;
        LoadCredential = lib.mapAttrsToList (name: path: "${name}:${path}") cfg.credentialFiles;
        Restart = "on-failure";
        RestartSec = 5;

        DynamicUser = true;
        StateDirectory = "logchef";
        StateDirectoryMode = "0700";
        WorkingDirectory = stateDir;
        UMask = "0077";

        AmbientCapabilities = lib.optional (cfg.settings.server.port < 1024) "CAP_NET_BIND_SERVICE";
        # An empty list would drop the line and keep every capability.
        CapabilityBoundingSet = if cfg.settings.server.port < 1024 then "CAP_NET_BIND_SERVICE" else "";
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
