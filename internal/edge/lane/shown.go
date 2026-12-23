package lane

import (
	"context"
	"os"
	"path/filepath"
)

// shown writes a file of a diff for a reviewer. A picture, a font or another
// known kind of no text is a line with its kind, size and git object id, and
// the text that is in it: only when the ending of its name and its first bytes
// both say so, for a program can begin with the bytes of either. Bytes with
// no NUL, or nearly all of them text, are a text all the same. Any other file is
// poured: a character that a terminal obeys, or that shows nothing, is <U+001B>,
// and a byte that is no UTF-8 is <byte ff>. A "<" that would read as one of these is
// <U+003C>, so two files that differ never read the same.
const shown = `/usr/bin/perl -e '
	my $name = shift; my $b;
	open(my $in, "<", $name) or die "$name: $!\n"; binmode $in; binmode STDOUT;
	{ local $/; $b = <$in>; } $b = "" unless defined $b;
	my $kind = "";
	for (["PNG picture", "png|apng", "\x89PNG\r\n\x1a\n.{4}IHDR"], ["JPEG picture", "jpe?g|jfif", "\xff\xd8\xff"],
		["GIF picture", "gif", "GIF8[79]a"], ["WebP picture", "webp", "RIFF.{4}WEBP"], ["BMP picture", "bmp", "BM.{4}\0{4}"],
		["TIFF picture", "tiff?", "II\\x2a\\0|MM\\0\\x2a"], ["icon", "ico", "\0\0\1\0"], ["WOFF font", "woff", "wOFF"], ["WOFF2 font", "woff2", "wOF2"],
		["OpenType font", "otf", "OTTO"], ["TrueType font", "ttf|ttc", "\0\1\0\0\0|true\0|ttcf"],
		["AVIF, HEIC or MP4 file", "avif|hei[cf]|mp4|m4[av]|mov", ".{4}ftyp"], ["WebM film", "webm|mkv", "\x1a\x45\xdf\xa3"],
		["MP3 sound", "mp3", "ID3|\xff[\xfa\xfb\xf2\xf3]"], ["Ogg sound", "og[gav]|opus", "OggS\0"], ["WAV sound", "wav", "RIFF.{4}WAVE"],
		["PDF file", "pdf", "%PDF-"], ["gzip archive", "gz|tgz", "\x1f\x8b\x08"],
		["zip archive", "zip|jar|docx|xlsx|pptx|epub|whl", "PK\x03\x04"], ["WebAssembly program", "wasm", "\0asm"]) {
		my ($says, $ending, $first) = @$_;
		$kind = $says if $name =~ /\.(?:$ending)\z/i && $b =~ /\A(?:$first)/s;
	}
	my $size = length $b; my $odd = ($b =~ tr/\t\n\r\x20-\x7e//c);
	if ($kind eq "" || $b !~ /\0/ || $odd < 200 && $odd * 10 < $size) {
		$b =~ s{([\t\n\x20-\x3b\x3d-\x7e]+|\r(?=\n)|<(?!U\+|byte\ |not\ text>))
			|([\x00-\x7f]|[\xc2-\xdf][\x80-\xbf]|\xe0[\xa0-\xbf][\x80-\xbf]|[\xe1-\xec\xee\xef][\x80-\xbf]{2}|\xed[\x80-\x9f][\x80-\xbf]
				|\xf0[\x90-\xbf][\x80-\xbf]{2}|[\xf1-\xf3][\x80-\xbf]{3}|\xf4[\x80-\x8f][\x80-\xbf]{2})|(.)}{
			my ($plain, $char, $byte) = ($1, $2, $3);
			if (defined $plain) { $plain } elsif (defined $byte) { sprintf "<byte %02x>", ord $byte } else {
				my $c = $char; utf8::decode($c);
				$c =~ /[<\p{Cc}\p{Cf}\p{Co}\p{Zl}\p{Zp}\p{Default_Ignorable_Code_Point}]/ ? sprintf("<U+%04X>", ord $c) : $char
			}
		}gsex;
		print $b; exit 0;
	}
	open(my $git, "-|", "git", "hash-object", "--no-filters", "--", $name =~ m{\A/} ? $name : "./$name") or die "git: $!\n";
	my $id = <$git>; close $git or die "git hash-object failed\n"; chomp $id;
	print "<not text> $kind, $size bytes, git object $id\n";
	my ($left, $more, $runs, $short) = (2000, 0, 0, 0);
	$b =~ tr/\t\n\r/   /;
	while ($b =~ /([\x20-\x7e]+)/g) {
		my $s = $1; $s =~ s/56789:CDEFGHIJSTUVWXYZcdefghijstuvwxyz//; # a table of every JPEG
		next if $s =~ /\A *\z/;
		if (length $s < 16) { $runs++; $short += length $s; next }
		my $now = substr $s, 0, $left; $left -= length $now; $more += length($s) - length $now;
		print "text in it: $now\n" if $now ne "";
	}
	print "more text in it is not shown: $more bytes\n" if $more;
	print "text in it in runs under 16 characters is not shown: $runs runs, $short characters\n" if $runs;
' --`

// shownAll makes every diff of dst go through shown, by any git command. This
// file goes before each .gitattributes of the commits, which could call a
// text binary, name a program for it or ask for another encoding of it. A
// diff.external would still go before it: the fence gives git no config but
// that of dst, which the lane wrote.
func shownAll(ctx context.Context, dst string) error {
	// Git takes no attribute for a link, so where one leads goes by the default.
	for _, kv := range [][2]string{{"diff.ultron-shown.textconv", shown}, {"diff.default.textconv", shown}, {"diff.default.binary", "false"}} {
		if _, err := run(ctx, dst, nil, "config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	info := filepath.Join(dst, ".git", "info")
	if err := os.MkdirAll(info, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(info, "attributes"), []byte("* diff=ultron-shown -text !eol !ident !filter !working-tree-encoding\n"), 0o600)
}
