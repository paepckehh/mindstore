# Mindstore
# NEVER MODIFY FILE - GENERATED EXAMPLE READ-ONLY
# 
# authelia sso config { 
#              client_id = infra.mindstore.hostname;
#              client_name = infra.mindstore.hostname;
#              client_secret = infra.sso.oidc.hash;
#              public = false;
#              authorization_policy = infra.sso.oidc.policy;
#              require_pkce = false;
#              scopes = infra.sso.oidc.scopes;
#              pkce_challenge_method = infra.sso.oidc.method;
#              redirect_uris = ["${infra.mindstore.url}/api/auth/callback"];
#              response_types = infra.sso.oidc.response.code;
#              grant_types = "authorization_code";
# }
{
  lib,
  infra,
  ...
}:
lib.mkMerge [
  (import /etc/nixos/lib/proxy.nix {
    inherit infra;
    name = "mindstore";
  })
  {
  #################
  #-=# SYSTEMD #=-#
  #################
  systemd.services.mindstore = {
    after = ["network.target"];
    requires = ["network.target"];
    wants = ["network.target"];
    wantedBy = ["multi-user.target"];
    description = "mindstore";
    environment = {
      BIND_ADDR = "${infra.localhost.ip}:${toString infra.mindstore.localbind.port.http}";
      BRAND_NAME = "Debitor";
      BRAND_COMPANY_NAME = "Debitor Inkasso GmbH";
      BRAND_LOGO_URL = "https://res.dbt.corp/branding/debitor.png";
      BRAND_LOGO_DARK_URL = "https://res.dbt.corp/branding/debitor_dark.svg";
      OIDC_ISSUER = infra.sso.url;
      OIDC_CLIENT_ID = infra.mindstore.hostname;
      OIDC_CLIENT_SECRET = infra.sso.oidc.secret;
      OIDC_REDIRECT_URL = "${infra.mindstore.url}/api/auth/callback";
      OPENAPI_AGENT_URL = infra.ai.worker.one;
      OPENAPI_AGENT_TOKEN = infra.ai.token;
      OPENAPI_AGENT_MODEL = "latest";
      MINDSTORE_DB_DIR = "/var/lib/${infra.mindstore.hostname}/db";
      MINDSTORE_DB_BACKUP_DIR = "/var/lib/${infra.mindstore.hostname}/backup";
      MINDSTORE_STORE_DIR = "/var/lib/${infra.mindstore.hostname}/store";
      MINDSTORE_IDX_DIR = "/var/lib/${infra.mindstore.hostname}/idx";
      MINDSTORE_REPO = "https://git.dbt.corp/crush/mindstore";
      MINDSTORE_LOGIN_LINE1 = "Der Mindstore Hive der Debitor-Inkasso GmbH.";
      MINDSTORE_LOGIN_LINE2 = "⛅ Eine Debitor interne DebiCloud App. ⛅";
      MINDSTORE_LOGIN_LINE3 = "👍 Hab einen guten Start in den Tag! 👍";
    };
      serviceConfig =
        infra.systemd.hardening.go
        // {
          ExecStart = "/nix/persist/root/bin/mindstore";
          LogsDirectory = infra.mindstore.hostname;
          RuntimeDirectory = infra.mindstore.hostname;
          StateDirectory = infra.mindstore.hostname;
          WorkingDirectory = "/var/lib/${infra.mindstore.hostname}";
        };
    };
  }
]
