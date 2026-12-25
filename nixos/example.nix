# Plain NixOS example: imports the generic module, uses only standard NixOS options.
{ ... }:
{
  imports = [ ./module.nix ];

  services.mindstore = {
    enable = true;
    publicUrl = "https://mindstore.example.com";
    bindAddr = "127.0.0.1:7230";
    environmentFile = "/run/secrets/mindstore.env";

    oidc = {
      issuer = "https://sso.example.com";
      clientId = "mindstore";
      adminGroup = "admin-mindstore";
      providerName = "Authelia";
    };

    brand = {
      name = "Mindstore";
      companyName = "Example GmbH";
      logoUrl = "https://cdn.example.com/branding/logo.png";
      logoDarkUrl = "https://cdn.example.com/branding/logo-dark.svg";
      vendorUrl = "https://example.com";
    };

    login = {
      line1 = "Willkommen im Mindstore.";
      line2 = "Ein lebendiger Gedächtnisraum für das ganze Team.";
      line3 = "Hab einen guten Start in den Tag!";
    };

    agent = {
      url = "https://ai.example.com/v1";
      model = "latest";
    };

    repo = "https://git.example.com/team/mindstore";
  };

  # Secrets stay out of the Nix store; /run/secrets/mindstore.env (0600) contains e.g.:
  #   OIDC_CLIENT_SECRET=replace-me
  #   OPENAPI_AGENT_TOKEN=replace-me
  #   OPENAI_OCR_TOKEN=replace-me
  #   MINDSTORE_SESSION_KEY=<at least 32 chars; optional>
  # Provision it via agenix/sops-nix or a tmpfiles rule.

  services.caddy = {
    enable = true;
    virtualHosts."mindstore.example.com".extraConfig = ''
      reverse_proxy 127.0.0.1:7230
    '';
  };

  networking.firewall.allowedTCPPorts = [
    80
    443
  ];
}
