class Q0 < Formula
  desc "Query log files with SQLite and summarize changes locally"
  homepage "https://github.com/cahlchang/q0"
  version "2.1.0"
  license "MIT"

  on_macos do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v2.1.0/q0-darwin-arm64.tar.gz"
      sha256 "dc36555115d9cc6097f2e5b510c49461e05b383eed0bdb2766bf33d163d3f6d6"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v2.1.0/q0-darwin-amd64.tar.gz"
      sha256 "ea0c3177ff5398c5677f61a95ad46e4546cdf133f6eced1970c9fb6a61280aea"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v2.1.0/q0-linux-arm64.tar.gz"
      sha256 "5629ecac410d97ba54302e50a2dde3a0e568217d04dc1445f5870d21de7d027e"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v2.1.0/q0-linux-amd64.tar.gz"
      sha256 "2c293720785f7f4b403ae5a1a040e1b7a988920117409b6d97341d912f73c4d4"
    end
  end

  def install
    libexec.install "q0", "q0-runtime"
    bin.install_symlink libexec/"q0"
    doc.install "THIRD_PARTY.txt"
  end

  test do
    assert_equal version.to_s, shell_output("#{bin}/q0 version").strip
    (testpath/"events.log").write "INFO start\nERROR timeout\n"
    assert_equal "1", shell_output("#{bin}/q0 -c ERROR events.log").strip
    assert_predicate libexec/"q0-runtime/llama-completion", :executable?
  end
end
