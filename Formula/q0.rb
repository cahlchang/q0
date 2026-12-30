class Q0 < Formula
  desc "Query log files with SQLite and summarize changes locally"
  homepage "https://github.com/cahlchang/q0"
  version "2.2.0"
  license "MIT"

  on_macos do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v2.2.0/q0-darwin-arm64.tar.gz"
      sha256 "3afa2683dd48f2880c0e290fa6ab1479ab21204a8a7c32806a005f770117d101"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v2.2.0/q0-darwin-amd64.tar.gz"
      sha256 "1d9cfdfc47029e8544bc4aa4432d4c12334d35294699ac041d8202bcdfa49bb6"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v2.2.0/q0-linux-arm64.tar.gz"
      sha256 "a61d4f34248d657f8a9aa358381fa98c20f9e81550652f788f6dd3439e04ee34"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v2.2.0/q0-linux-amd64.tar.gz"
      sha256 "43c22651ba12843a4f58a67860157db8818204b887c5d73f0dea99b8962ed739"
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
