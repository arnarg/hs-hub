{ lib, buildGoModule }:
buildGoModule {
  pname = "hs-hub";
  version = "0.2.0";

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../cmd
      ../internal
    ];
  };

  # Standard library only.
  vendorHash = null;

  subPackages = [
    "cmd/hs-hub"
    "cmd/hs-prom-sd"
  ];

  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
  ];

  meta = {
    description = "Publishes services announced by tailnet nodes as Headscale extra DNS records and Prometheus targets";
    mainProgram = "hs-hub";
    platforms = lib.platforms.linux;
  };
}
