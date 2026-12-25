# Generic NixOS module for mindstore; needs only nixpkgs, no local infra helpers.
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.mindstore;
  statePath = "/var/lib/${cfg.stateDirectory}";

  oidcRedirectUrl =
    if cfg.oidc.redirectUrl != "" then
      cfg.oidc.redirectUrl
    else if cfg.publicUrl != "" then
      "${lib.removeSuffix "/" cfg.publicUrl}/api/auth/callback"
    else
      "";

  optionalEnv = name: value: lib.optionalAttrs (value != null && value != "") { "${name}" = value; };

  environment = {
    BIND_ADDR = cfg.bindAddr;
    MINDSTORE_DB_DIR = "${statePath}/db";
    MINDSTORE_DB_BACKUP_DIR = "${statePath}/backup";
    MINDSTORE_STORE_DIR = "${statePath}/store";
    MINDSTORE_IDX_DIR = "${statePath}/idx";
  }
  // optionalEnv "BRAND_NAME" cfg.brand.name
  // optionalEnv "BRAND_COMPANY_NAME" cfg.brand.companyName
  // optionalEnv "BRAND_LOGO_URL" cfg.brand.logoUrl
  // optionalEnv "BRAND_LOGO_DARK_URL" cfg.brand.logoDarkUrl
  // optionalEnv "BRAND_VENDOR_URL" cfg.brand.vendorUrl
  // optionalEnv "MINDSTORE_LOGIN_LINE1" cfg.login.line1
  // optionalEnv "MINDSTORE_LOGIN_LINE2" cfg.login.line2
  // optionalEnv "MINDSTORE_LOGIN_LINE3" cfg.login.line3
  // optionalEnv "OIDC_ISSUER" cfg.oidc.issuer
  // optionalEnv "OIDC_CLIENT_ID" cfg.oidc.clientId
  // optionalEnv "OIDC_REDIRECT_URL" oidcRedirectUrl
  // optionalEnv "OIDC_ADMIN_GROUP" cfg.oidc.adminGroup
  // optionalEnv "OIDC_PROVIDER_NAME" cfg.oidc.providerName
  // optionalEnv "OPENAPI_AGENT_URL" cfg.agent.url
  // optionalEnv "OPENAPI_AGENT_MODEL" cfg.agent.model
  // optionalEnv "OPENAI_OCR_URL" cfg.ocr.url
  // optionalEnv "OPENAI_OCR_MODEL" cfg.ocr.model
  // optionalEnv "MINDSTORE_OCR_LANG" cfg.ocr.language
  // optionalEnv "MINDSTORE_REPO" cfg.repo
  // optionalEnv "MINDSTORE_TRASH_TTL" cfg.trashTtl
  // lib.optionalAttrs cfg.debug { DEBUG = "true"; }
  // lib.mapAttrs (_: toString) cfg.extraEnvironment;

  hardening = {
    AmbientCapabilities = [ "CAP_NET_BIND_SERVICE" ];
    CapabilityBoundingSet = [ "CAP_NET_BIND_SERVICE" ];
    DynamicUser = true;
    LockPersonality = true;
    MemoryDenyWriteExecute = true;
    NoNewPrivileges = true;
    NonBlocking = true;
    PrivateDevices = true;
    ProtectClock = true;
    ProtectControlGroups = true;
    ProtectHome = true;
    ProtectHostname = true;
    ProtectKernelLogs = true;
    ProtectKernelModules = true;
    ProtectKernelTunables = true;
    ProtectSystem = "strict";
    Restart = "on-failure";
    RestrictAddressFamilies = [
      "AF_UNIX"
      "AF_INET"
      "AF_INET6"
    ];
    RestrictNamespaces = true;
    RestrictRealtime = true;
    SystemCallArchitectures = "native";
    SystemCallFilter = [
      "@system-service"
      "@chown"
      "~@aio"
      "~@keyring"
      "~@memlock"
      "~@setuid"
      "~@timer"
    ];
    KillMode = "process";
  };
in
{
  options.services.mindstore = {
    enable = lib.mkEnableOption "mindstore";

    package = lib.mkOption {
      type = lib.types.package;
      default = pkgs.callPackage ./package.nix { };
      defaultText = lib.literalExpression "pkgs.callPackage ./package.nix { }";
      description = "mindstore package providing bin/mindstore.";
    };

    stateDirectory = lib.mkOption {
      type = lib.types.str;
      default = "mindstore";
      description = "systemd StateDirectory name below /var/lib; stores db, backup, store and idx.";
    };

    bindAddr = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1:7230";
      description = "HTTP listen address.";
    };

    publicUrl = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "Public base URL; used to derive the OIDC callback unless oidc.redirectUrl is set.";
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      description = "Root-readable systemd EnvironmentFile for secrets such as OIDC_CLIENT_SECRET, OPENAPI_AGENT_TOKEN and OPENAI_OCR_TOKEN.";
    };

    extraEnvironment = lib.mkOption {
      type = lib.types.attrsOf (lib.types.either lib.types.str lib.types.int);
      default = { };
      description = "Additional environment variables.";
    };

    oidc = {
      issuer = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "OIDC issuer URL.";
      };
      clientId = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "OIDC client ID.";
      };
      redirectUrl = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "OIDC callback URL; defaults to <publicUrl>/api/auth/callback.";
      };
      adminGroup = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "OIDC group claim granting space admin.";
      };
      providerName = lib.mkOption {
        type = lib.types.str;
        default = "Authelia";
        description = "Provider label shown in the UI.";
      };
    };

    brand = {
      name = lib.mkOption {
        type = lib.types.str;
        default = "mindstore";
        description = "Brand name in the HUD and login popover.";
      };
      companyName = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Company line under the brand.";
      };
      logoUrl = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Light brand logo URL.";
      };
      logoDarkUrl = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Dark brand logo URL.";
      };
      vendorUrl = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Optional vendor link URL.";
      };
    };

    login = {
      line1 = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "First login-popover line.";
      };
      line2 = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Second login-popover line.";
      };
      line3 = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Third login-popover line.";
      };
    };

    agent = {
      url = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "OpenAI-compatible base URL for ATLAS.";
      };
      model = lib.mkOption {
        type = lib.types.str;
        default = "latest";
        description = "Model name for ATLAS.";
      };
    };

    ocr = {
      url = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "OpenAI-compatible base URL for LLM OCR.";
      };
      model = lib.mkOption {
        type = lib.types.str;
        default = "latest";
        description = "Model name for LLM OCR.";
      };
      language = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Optional tesseract language parameter.";
      };
    };

    repo = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "Repository URL shown in config metadata.";
    };

    trashTtl = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "Trash auto-purge duration, e.g. 720h; a negative value disables it.";
    };

    debug = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Enable request debug logs.";
    };
  };

  config = lib.mkIf cfg.enable {
    systemd.services.mindstore = {
      description = "mindstore";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ];
      wants = [ "network.target" ];
      environment = environment;
      serviceConfig =
        hardening
        // {
          ExecStart = "${cfg.package}/bin/mindstore";
          StateDirectory = cfg.stateDirectory;
          RuntimeDirectory = cfg.stateDirectory;
          LogsDirectory = cfg.stateDirectory;
          WorkingDirectory = statePath;
        }
        // lib.optionalAttrs (cfg.environmentFile != null) {
          EnvironmentFile = cfg.environmentFile;
        };
    };
  };
}
