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
      # Drop this override once the pinned nixpkgs includes Go 1.27.5.
      goCurrent =
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          go = pkgs.go_1_27;
          version = "1.27.5";
        in
        if pkgs.lib.versionAtLeast go.version version then
          go
        else
          go.overrideAttrs {
            inherit version;
            src = pkgs.fetchurl {
              url = "https://go.dev/dl/go${version}.src.tar.gz";
              hash = "sha256-cri6xmlmaxpycG8HA7q/iTbzFhg6/UzcR5rbKlmzR3k=";
            };
          };
      go122 = system: nixpkgs-go122.legacyPackages.${system}.go_1_22;
      # A pinned module proxy lets both toolchains build offline in the sandbox.
      moduleProxy =
        system:
        (nixpkgs.legacyPackages.${system}.buildGoModule {
          name = "gofs-dependencies";
          src = nixpkgs.lib.fileset.toSource {
            root = ./.;
            fileset = nixpkgs.lib.fileset.unions [
              ./go.mod
              ./go.sum
            ];
          };
          proxyVendor = true;
          # Include the full graph for module commands in the offline shell.
          modPostBuild = "go mod download all";
          vendorHash = "sha256-WssK/dKJa82w32mRbi95BrnF1F0Ug/BF8sQ536gHa4U=";
        }).goModules;
      goEnv = system: {
        GOTOOLCHAIN = "local";
        GOPROXY = "file://${moduleProxy system}";
        GOSUMDB = "off";
        GOFLAGS = "-mod=readonly";
        GOWORK = "off";
      };
      goEnvArgs =
        system:
        nixpkgs.lib.escapeShellArgs (
          nixpkgs.lib.mapAttrsToList (key: value: "${key}=${value}") (goEnv system)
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
                goEnv system
                // {
                  nativeBuildInputs = [
                    go
                    pkgs.acl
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
            entry = "${pkgs.coreutils}/bin/env ${goEnvArgs system} ${goCurrent system}/bin/go ${command} ./...";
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
          # Includes build-tag filtering and score fixes since v0.3.0.
          gomu = pkgs.buildGoModule rec {
            pname = "gomu";
            version = "0.3.0-unstable-2026-11-11";
            src = pkgs.fetchFromGitHub {
              owner = "sivchari";
              repo = "gomu";
              rev = "15c32f98ab6fe873e34471a5e2165d3343106eed";
              hash = "sha256-R0abXuvQBpykPoZ4it+sSQ+fBEvZl3a5xieNxKav06c=";
            };
            vendorHash = "sha256-Xbkzx6Yvs6R3N/XRD/MGxDfwkHGYNylfDH9Kdk8Ib/g=";
            subPackages = [ "cmd/gomu" ];
            ldflags = [
              "-X main.version=${version}"
              "-X main.commit=${src.rev}"
            ];
            # For a single file, run go list in its containing package.
            postPatch = ''
              substituteInPlace internal/analysis/buildcontext.go \
                --replace-fail 'cfg := &packages.Config{' \
                'if info, err := os.Stat(absDir); err == nil && !info.IsDir() {
                    absDir = filepath.Dir(absDir)
                }
                cfg := &packages.Config{'
            '';
          };
          shellFor =
            go:
            pkgs.mkShell (
              goEnv system
              // {
                packages = [
                  go
                  pkgs.acl
                  pkgs.btrfs-progs
                  pkgs.e2fsprogs
                  pkgs.xfsprogs
                  pkgs.strace
                  pkgs.gopls
                  gobra
                  pkgs.z3
                  gomu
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
