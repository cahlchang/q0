class Q0 < Formula
  desc "Query log files with SQLite and summarize changes locally"
  homepage "https://github.com/cahlchang/q0"
  version "2.1.1"
  license "MIT"

  on_macos do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v2.1.1/q0-darwin-arm64.tar.gz"
      sha256 "8c4ae7bae48217bb518cc27bc2e38c58e7861317f343d407ddb742f0c4c06142"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v2.1.1/q0-darwin-amd64.tar.gz"
      sha256 "5d66db08e2ba03cbbc40099fbc134e1deba579dc3cf4863c5860d42d79f9d32f"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v2.1.1/q0-linux-arm64.tar.gz"
      sha256 "acc927470c62f490e6da205b1164adaf9f87c470bd4b3ed37bd4fab53fe3a3d3"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v2.1.1/q0-linux-amd64.tar.gz"
      sha256 "10c5238e743dc9b44ebc3fa8bac7c4e26163e351da6ffd996931e8613b629de8"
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
