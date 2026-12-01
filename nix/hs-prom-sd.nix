{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.hs-prom-sd;
  prom = config.services.prometheus;

  inherit (lib)
    mkEnableOption
    mkIf
    mkOption
    types
    ;

  stateDir = "/var/lib/hs-prom-sd";

  args = [
    "-socket=${cfg.socket}"
    "-tag=${cfg.tag}"
    "-manifest-port=${toString cfg.manifestPort}"
    "-output=${cfg.outputPath}"
    "-state=${stateDir}/state.json"
    "-interval=${cfg.interval}"
    "-grace=${cfg.grace}"
    "-fetch-timeout=${cfg.fetchTimeout}"
    "-log-level=${cfg.logLevel}"
  ]
  ++ cfg.extraArgs;
in
{
  options.services.hs-prom-sd = {
    enable = mkEnableOption "hs-prom-sd, which writes the Prometheus metrics endpoints announced by tailnet nodes to a file_sd targets file";

    package = mkOption {
      type = types.package;
      default = pkgs.callPackage ./package.nix { };
      defaultText = lib.literalExpression "pkgs.callPackage ./package.nix { }";
      description = "The hs-hub package to use, which also holds hs-prom-sd.";
    };

    socket = mkOption {
      type = types.str;
      default = "/run/tailscale/tailscaled.sock";
      description = "Path to tailscaled's LocalAPI socket.";
    };

    tag = mkOption {
      type = types.str;
      default = "tag:server";
      description = ''
        Tag a node must carry for its manifest to be fetched. The tailnet
        policy must let this host reach `<tag>:<manifestPort>`, otherwise the
        nodes are not visible as peers, and the announced metrics ports,
        otherwise scrapes fail.
      '';
    };

    manifestPort = mkOption {
      type = types.port;
      default = 7777;
      description = "Port nodes serve `/services.json` on.";
    };

    interval = mkOption {
      type = types.str;
      default = "30s";
      description = "Time between rounds (Go duration).";
    };

    grace = mkOption {
      type = types.str;
      default = "10m";
      description = ''
        How long targets of unreachable or departed nodes are kept (Go
        duration). Prometheus keeps scraping them meanwhile, so `up` drops
        to 0 and can be alerted on.
      '';
    };

    fetchTimeout = mkOption {
      type = types.str;
      default = "3s";
      description = "Timeout for a single manifest fetch (Go duration).";
    };

    logLevel = mkOption {
      type = types.enum [
        "debug"
        "info"
        "warn"
        "error"
      ];
      default = "info";
      description = "Log level.";
    };

    outputPath = mkOption {
      type = types.str;
      default = "${stateDir}/targets.json";
      readOnly = true;
      description = "The targets file, for a Prometheus `file_sd_configs` entry.";
    };

    configurePrometheus = mkOption {
      type = types.bool;
      default = true;
      description = ''
        Add a scrape config reading the targets file to the local
        Prometheus, if it is enabled. Each target sets its own `job` label,
        so one scrape config covers every job.
      '';
    };

    jobName = mkOption {
      type = types.str;
      default = "tailnet";
      description = ''
        `job_name` of the scrape config added by `configurePrometheus`. The
        targets override the `job` label, so this only names the scrape
        config.
      '';
    };

    extraArgs = mkOption {
      type = types.listOf types.str;
      default = [ ];
      description = "Extra command line arguments.";
    };
  };

  config = mkIf cfg.enable {
    users.users.hs-prom-sd = {
      isSystemUser = true;
      group = "hs-prom-sd";
    };
    users.groups.hs-prom-sd = { };

    # Create the directory and an empty targets file at boot, so Prometheus
    # finds a valid file before the first round has completed.
    systemd.tmpfiles.rules = [
      "d ${stateDir} 0755 hs-prom-sd hs-prom-sd -"
      "f ${cfg.outputPath} 0644 hs-prom-sd hs-prom-sd - []"
    ];

    services.prometheus.scrapeConfigs = mkIf (cfg.configurePrometheus && prom.enable) [
      {
        job_name = cfg.jobName;
        file_sd_configs = [ { files = [ cfg.outputPath ]; } ];
      }
    ];

    systemd.services.hs-prom-sd = {
      description = "Write Prometheus targets announced by tailnet nodes";
      wantedBy = [ "multi-user.target" ];
      wants = [ "tailscaled.service" ];
      after = [
        "network-online.target"
        "tailscaled.service"
      ];
      requires = [ "network-online.target" ];

      serviceConfig = {
        ExecStart = lib.escapeShellArgs ([ (lib.getExe' cfg.package "hs-prom-sd") ] ++ args);
        ExecReload = "${pkgs.coreutils}/bin/kill -HUP $MAINPID";
        Restart = "always";
        RestartSec = "5s";

        User = "hs-prom-sd";
        Group = "hs-prom-sd";
        StateDirectory = "hs-prom-sd";
        StateDirectoryMode = "0755";
        UMask = "0022";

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
        ProtectProc = "invisible";
        ProtectSystem = "strict";
        RestrictAddressFamilies = [
          "AF_UNIX"
          "AF_INET"
          "AF_INET6"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [
          "@system-service"
          "~@privileged"
        ];
      };
    };
  };
}
