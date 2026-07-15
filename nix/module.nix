{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.punchcard;

  usesLocalPostgres = cfg.database.type == "postgresql" && cfg.database.createLocally;

  databaseUrl =
    if cfg.database.url != null then
      cfg.database.url
    else if cfg.database.type == "postgresql" then
      "postgres:///punchcard?host=/run/postgresql"
    else
      "/var/lib/punchcard/punchcard.db";
in
{
  options.services.punchcard = {
    enable = lib.mkEnableOption "Punchcard time tracking";

    package = lib.mkOption {
      type = lib.types.package;
      default = pkgs.callPackage ./package.nix { };
      defaultText = lib.literalExpression "pkgs.callPackage ./package.nix { }";
      description = "Punchcard package to run.";
    };

    port = lib.mkOption {
      type = lib.types.port;
      default = 8080;
      description = "Port the HTTP server listens on.";
    };

    database = {
      type = lib.mkOption {
        type = lib.types.enum [
          "sqlite"
          "postgresql"
        ];
        default = "sqlite";
        description = "Database backend.";
      };

      createLocally = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = ''
          Provision a local PostgreSQL database and user via peer
          authentication. Only used when {option}`database.type` is
          `postgresql`.
        '';
      };

      url = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        example = "postgres://punchcard@db.example.com/punchcard";
        description = ''
          DATABASE_URL passed to punchcard. Overrides the URL derived from
          {option}`database.type`. Put URLs containing credentials into
          {option}`environmentFile` instead.
        '';
      };
    };

    oidc = {
      issuerUrl = lib.mkOption {
        type = lib.types.str;
        example = "https://auth.example.com";
        description = "OIDC issuer URL.";
      };

      clientId = lib.mkOption {
        type = lib.types.str;
        description = "OIDC client ID.";
      };

      redirectUrl = lib.mkOption {
        type = lib.types.str;
        example = "https://punchcard.example.com/callback";
        description = "OIDC redirect URL of this instance.";
      };
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.path;
      default = null;
      description = ''
        Environment file with secrets, e.g. `OIDC_CLIENT_SECRET=...` or a
        `DATABASE_URL` containing credentials.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion =
          cfg.database.type == "postgresql"
          || cfg.database.url == null
          || !(lib.hasPrefix "postgres" cfg.database.url);
        message = "services.punchcard: set database.type = \"postgresql\" when database.url points at PostgreSQL.";
      }
    ];

    users.users.punchcard = {
      isSystemUser = true;
      group = "punchcard";
    };

    users.groups.punchcard = { };

    services.postgresql = lib.mkIf usesLocalPostgres {
      enable = true;
      ensureDatabases = [ "punchcard" ];
      ensureUsers = [
        {
          name = "punchcard";
          ensureDBOwnership = true;
        }
      ];
    };

    systemd.services.punchcard = {
      description = "Punchcard time tracking";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ] ++ lib.optional usesLocalPostgres "postgresql.target";
      requires = lib.optional usesLocalPostgres "postgresql.target";

      environment = {
        PORT = toString cfg.port;
        DATABASE_URL = databaseUrl;
        OIDC_ISSUER_URL = cfg.oidc.issuerUrl;
        OIDC_CLIENT_ID = cfg.oidc.clientId;
        OIDC_REDIRECT_URL = cfg.oidc.redirectUrl;
      };

      serviceConfig = {
        ExecStart = lib.getExe cfg.package;
        User = "punchcard";
        Group = "punchcard";
        StateDirectory = "punchcard";
        WorkingDirectory = "/var/lib/punchcard";
        EnvironmentFile = lib.optional (cfg.environmentFile != null) cfg.environmentFile;
        Restart = "on-failure";

        # Hardening
        CapabilityBoundingSet = "";
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        NoNewPrivileges = true;
        PrivateDevices = true;
        PrivateTmp = true;
        ProtectClock = true;
        ProtectControlGroups = true;
        ProtectHome = true;
        ProtectHostname = true;
        ProtectKernelLogs = true;
        ProtectKernelModules = true;
        ProtectKernelTunables = true;
        ProtectSystem = "strict";
        RestrictAddressFamilies = [
          "AF_INET"
          "AF_INET6"
          "AF_UNIX"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [ "@system-service" ];
      };
    };
  };
}
