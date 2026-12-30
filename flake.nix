{
  description = "Mimori managed sessions for goda.vim";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  outputs = { self, nixpkgs }:
    let
      eachSystem = nixpkgs.lib.genAttrs [ "aarch64-darwin" "x86_64-linux" "aarch64-linux" ];
    in {
      packages = eachSystem (system:
        let
          pkgs = import nixpkgs { inherit system; };
          node = pkgs.nodejs_24;
          html = pkgs.runCommand "mimori-html" {
            nativeBuildInputs = [ pkgs.swift ];
            buildInputs = [ pkgs.apple-sdk_26 ];
          } ''
            export HOME="$TMPDIR"
            swiftc -O -target arm64-apple-macosx26.0 -L${pkgs.swift}/lib ${./html}/main.swift -o "$out"
          '';
          voice = pkgs.runCommand "mimori-voice" {
            nativeBuildInputs = [ pkgs.swift ];
            buildInputs = [ pkgs.apple-sdk_26 ];
          } ''
            export HOME="$TMPDIR"
            # Nix supplies Swift's system library stubs separately from the SDK.
            swiftc -O -target arm64-apple-macosx26.0 -L${pkgs.swift}/lib ${./voice}/main.swift -o "$out" \
              -Xlinker -sectcreate -Xlinker __TEXT -Xlinker __info_plist -Xlinker ${./voice}/Info.plist
          '';
          claude = pkgs.buildNpmPackage {
            pname = "mimori-claude";
            version = "0.3.358";
            src = ./providers/claude;
            nodejs = node;
            npmDepsHash = "sha256-kD6JQR0w2NGv1NpSvzHRzO9Ox+7hvPHzWu5jZUZDWdo=";
            npmFlags = [ "--ignore-scripts" ];
            dontNpmBuild = true;
            installPhase = ''
              mkdir -p "$out"
              cp -R node_modules bedrock.js bridge.js models.js tasks.js package.json "$out/"
            '';
          };
          runtime = pkgs.buildGoModule {
            pname = "mimori-goda";
            version = "2.0.0-dev";
            src = self;
            vendorHash = "sha256-qY1/fehGOkZH4tQzRNkT8IeFnJgefxRR7fuUBc/aqN8=";
            subPackages = [ "cmd/mimori-goda" "cmd/mimori" ];
            nativeCheckInputs = [ pkgs.git ];
            passthru.hasWork = true;
            meta.mainProgram = "mimori-goda";
            ldflags = [
              "-X github.com/ttak0422/mimori/v2/internal/runtime.node=${node}/bin/node"
              "-X github.com/ttak0422/mimori/v2/internal/runtime.bridge=${claude}/bridge.js"
            ] ++ pkgs.lib.optional pkgs.stdenv.hostPlatform.isDarwin
              "-X github.com/ttak0422/mimori/v2/internal/artifact.Viewer=${html}";
            checkPhase = "go test ./...";
          };
        in {
          inherit claude;
          neovim = pkgs.runCommand "mimori-nvim" {
            passthru.hasToggle = true;
            passthru.hasPanel = true;
            passthru.hasVoice = true;
            passthru.hasContext = true;
          } ''
            mkdir -p "$out"
            cp -R ${./lua} "$out/lua"
            ${pkgs.lib.optionalString pkgs.stdenv.hostPlatform.isDarwin ''
              mkdir -p "$out/libexec"
              ln -s ${html} "$out/libexec/mimori-html"
              ln -s ${voice} "$out/libexec/mimori-voice"
            ''}
          '';
          default = runtime;
          # Keep existing build commands working without selecting a harness.
          personal = runtime;
          business = runtime;
        });
      checks = eachSystem (system:
        let
          pkgs = import nixpkgs { inherit system; };
          packages = self.packages.${system};
          goda = pkgs.fetchFromGitHub {
            owner = "Shougo";
            repo = "goda.vim";
            rev = "2622e97b0f88dc4cf559baafbcea9e6efb4994cc";
            hash = "sha256-lmJP6NPICFh6kHuFswzcfk4SNt0ZAUWlPsmuv9M7TS8=";
          };
        in {
          inherit (packages) default;
          editor = pkgs.runCommand "mimori-editor-tests" {
            nativeBuildInputs = [ pkgs.python3 pkgs.neovim-unwrapped pkgs.git ];
          } ''
            nvim -u NONE -i NONE -n --headless -l ${./tests/editor.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/board.lua} ${packages.neovim} ${packages.default}/bin/mimori
            nvim -u NONE -i NONE -n --headless -l ${./tests/verification.lua} ${packages.neovim} ${packages.default}/bin/mimori
            nvim -u NONE -i NONE -n --headless -l ${./tests/dashboard.lua} ${packages.neovim} ${packages.default}/bin/mimori
            nvim -u NONE -i NONE -n --headless -l ${./tests/agents.lua} ${packages.neovim} ${packages.default}/bin/mimori
            nvim -u NONE -i NONE -n --headless -l ${./tests/board_screen.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/panel.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/reply_history.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/changes.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/workflow.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/context.lua} ${packages.neovim} ${packages.default}/bin/mimori
            nvim -u NONE -i NONE -n --headless -l ${./tests/completion.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/voice.lua} ${packages.neovim}
            python3 ${./tests/e2e}/run.py ${packages.default}/bin/mimori-goda ${goda} ${packages.neovim} \
              --with-claude --work-cli ${packages.default}/bin/mimori
            touch "$out"
          '';
        });
    };
}
