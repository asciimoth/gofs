{
  description = "Development environment for gofs";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    git-hooks.url = "github:cachix/git-hooks.nix";
    git-hooks.inputs.nixpkgs.follows = "nixpkgs";
    # Keep Go 1.22 available for compatibility checks.
    nixpkgs-go122.url = "github:NixOS/nixpkgs/nixos-24.11";
  };

  outputs =
    {
      self,
      nixpkgs,
      nixpkgs-go122,
      git-hooks,
    }:
    let
      eachSystem = nixpkgs.lib.genAttrs [
        "x86_64-linux"
        "aarch64-linux"
      ];
      # Go 1.27 includes the fuzztime deadline fix (golang/go#75804).
      goCurrent = system: nixpkgs.legacyPackages.${system}.go_1_27;
      go122 = system: nixpkgs-go122.legacyPackages.${system}.go_1_22;
      goEnv = {
        GOTOOLCHAIN = "local";
        GOPROXY = "off";
        GOSUMDB = "off";
        GOFLAGS = "-mod=readonly";
        GOWORK = "off";
      };
      goEnvArgs = nixpkgs.lib.escapeShellArgs (
        nixpkgs.lib.mapAttrsToList (key: value: "${key}=${value}") goEnv
      );
    in
    {
      checks = eachSystem (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          checkGo =
            go:
            pkgs.runCommand "gofs-go-${go.version}-check"
              (
                goEnv
                // {
                  nativeBuildInputs = [
                    go
                    pkgs.stdenv.cc
                  ];
                  src = pkgs.lib.cleanSource ./.;
                }
              )
              ''
                export HOME="$TMPDIR"
                export GOCACHE="$TMPDIR/go-cache"
                cd "$src"
                go build ./...
                go vet ./...
                go test -race -count=1 ./...
                touch "$out"
              '';
          goHook = name: command: {
            inherit name;
            enable = true;
            entry = "${pkgs.coreutils}/bin/env ${goEnvArgs} ${goCurrent system}/bin/go ${command} ./...";
            files = "(\\.go$|^go\\.(mod|sum)$)";
            pass_filenames = false;
            require_serial = true;
          };
        in
        {
          go = checkGo (goCurrent system);
          go122 = checkGo (go122 system);
          pre-commit-check = git-hooks.lib.${system}.run {
            src = ./.;
            default_stages = [ "pre-commit" ];
            hooks = {
              actionlint.enable = true;
              check-added-large-files.enable = true;
              check-case-conflicts.enable = true;
              check-json = {
                enable = true;
                files = ''(^flake\.lock$|\.json$)'';
                types = [ "file" ];
              };
              check-merge-conflicts.enable = true;
              check-toml.enable = true;
              check-yaml.enable = true;
              commitizen.enable = true;
              deadnix.enable = true;
              end-of-file-fixer.enable = true;
              gofmt.enable = true;
              go-test = goHook "Go tests" "test";
              go-vet = goHook "Go vet" "vet";
              just-fmt = {
                enable = true;
                name = "Justfile format";
                entry = "${pkgs.just}/bin/just --fmt --check";
                files = "^justfile$";
                pass_filenames = false;
              };
              markdownlint.enable = true;
              nixfmt.enable = true;
              shellcheck.enable = true;
              statix.enable = true;
              trim-trailing-whitespace.enable = true;
              typos.enable = true;
              yamllint = {
                enable = true;
                settings.configuration = ''
                  extends: default
                  rules:
                    document-start: disable
                    line-length: disable
                '';
              };
            };
          };
        }
      );

      formatter = eachSystem (system: nixpkgs.legacyPackages.${system}.nixfmt);

      devShells = eachSystem (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          hooks = self.checks.${system}.pre-commit-check;
          # The upstream tools bundle contains the Gobra CLI in its portable server JAR.
          gobraTools = pkgs.fetchurl {
            url = "https://github.com/viperproject/gobra-ide/releases/download/v3.1.2/GobraToolsLinux.zip";
            hash = "sha256-ifVu/9HLDTlq3UjXm/S1r9uUUqfWc3X2gDOkS4H+LIE=";
          };
          gobraJar = pkgs.runCommand "gobra.jar" { } ''
            ${pkgs.unzip}/bin/unzip -p ${gobraTools} server/server.jar > "$out"
          '';
          gobra = pkgs.writeShellScriptBin "gobra" ''
            export Z3_EXE=${pkgs.z3}/bin/z3
            exec ${pkgs.jdk21_headless}/bin/java -Xss128m -cp ${gobraJar} viper.gobra.GobraRunner "$@"
          '';
          shellFor =
            go:
            pkgs.mkShell (
              goEnv
              // {
                packages = [
                  go
                  pkgs.gopls
                  gobra
                  pkgs.govulncheck
                  pkgs.just
                ]
                ++ builtins.filter (package: package != pkgs.go) hooks.enabledPackages;
                inherit (hooks) shellHook;
              }
            );
        in
        {
          default = shellFor (goCurrent system);
          go122 = shellFor (go122 system);
        }
      );
    };
}
