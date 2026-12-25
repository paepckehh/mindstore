{ buildGoModule }:

let
  version = "0.0.100";
in
buildGoModule {
  pname = "mindstore";
  inherit version;

  src = builtins.path {
    path = ./..;
    name = "mindstore-source";
    filter =
      path: _:
      builtins.match ".*/(go\\.mod|go\\.sum|cmd|cmd/.*|internal|internal/.*|assets|assets/.*)" path
      != null;
  };

  vendorHash = "sha256-yfIz3KNav4XZuNKyx4jPxodLdjK94GK0lq/07KV7uJg=";
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X"
    "paepcke.de/mindstore/internal/version.Version=v${version}"
  ];
  doCheck = false;
}
