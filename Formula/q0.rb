class Q0 < Formula
  desc "Query log files with SQLite and summarize changes locally"
  homepage "https://github.com/cahlchang/q0"
  version "1.3.1"
  license "MIT"

  on_macos do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v1.3.1/q0-darwin-arm64.tar.gz"
      sha256 "f455fd339b474e21675c5c68c899e00d97b9f9948c12ab5295d0f3f474b0aa86"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v1.3.1/q0-darwin-amd64.tar.gz"
      sha256 "d1c68e158065a4d43231e15f1ce43446143ce0a5257f4cc73cbaa963ff6586d5"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v1.3.1/q0-linux-arm64.tar.gz"
      sha256 "5eab9d74cd93a2caac7a26aa321012d83ff380412debf07785eb955ce0d9b926"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v1.3.1/q0-linux-amd64.tar.gz"
      sha256 "08b18f0a0485af66bf9ec9ef961dca0d1d39a2d4280747ad5d570f05767c0c6c"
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
    assert_equal "[1]", shell_output("#{bin}/q0 -c ERROR events.log").strip
    assert_predicate libexec/"q0-runtime/llama-completion", :executable?
  end
end
