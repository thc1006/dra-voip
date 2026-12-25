#!/usr/bin/perl

# Copyright The DRA VoIP Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Usage: nodelog.pl PODS_DIR CONSOLE
#
# Copies the logs of the dra-voip-node containers under PODS_DIR, which is
# /var/log/pods, to CONSOLE until it is stopped. Every 0.2 s it reads each
# log from its start or the last pass to its end. Unless a log ended in
# the middle of a line, it then writes when the pass began, in whole
# seconds: CONSOLE has every line that was in a log by then. A log stays
# open until the end. The lines on CONSOLE are
#
#   g3-nodelog N LENGTH log POD_UID RESTARTS TEXT
#   g3-nodelog N LENGTH read SECONDS
#
# with N counted from 1, LENGTH the bytes after LENGTH's space, and
# RESTARTS the number in the name of the container's log, 0.log at first.

use strict;
use warnings;

my ($dir, $console) = @ARGV;
open(my $out, '>>', $console) or die "$console: $!";
my ($n, %opened, %seen, @logs) = (0);

sub put {
  my $text = shift;
  my $line = sprintf("g3-nodelog %d %d %s\n", ++$n, length $text, $text);
  while (length $line) {
    my $k = syswrite($out, $line) // die "$console: $!";
    substr($line, 0, $k) = '';
  }
}

# copy writes the lines that the log $l, in the CRI's format, got since
# the last pass. Parts of a long line, tagged P, are joined first. A line
# in another format, a read that fails or a log cut short ends the script.
sub copy {
  my $l = shift;
  my $b;
  while (sysread($l->{fh}, $b, 65536) // die "a log of $l->{uid}: $!") { $l->{rest} .= $b }
  die "a log of $l->{uid} was cut short" if (stat $l->{fh})[7] < sysseek($l->{fh}, 0, 1);
  while ($l->{rest} =~ s/^\S+ (stdout|stderr) (\S+) ?([^\n]*)\n//) {
    $l->{$1} .= $3;
    put("log $l->{uid} $l->{restarts} " . delete $l->{$1}) unless $2 =~ /^P/;
  }
  die "a line not in the CRI's format in a log of $l->{uid}" if $l->{rest} =~ /\n/;
}

# The console may be in the middle of a line.
syswrite($out, "\n");
while (1) {
  my $began = time;
  for my $name (glob "$dir/dra-voip-system_dra-voip-node-*/node/*.log") {
    my ($uid, $restarts) = $name =~ m{_([^_/]+)/node/(\d+)\.log$} or die "$name: not N.log";
    if (!open(my $fh, '<', $name)) {
      # It was removed since the glob.
      $!{ENOENT} && $opened{$name} or die "$name: $!";
    } elsif (!$seen{join ':', (stat $fh)[0, 1]}++) {
      $opened{$name} = 1;
      push @logs, {fh => $fh, uid => $uid, restarts => $restarts, rest => ''};
    }
  }
  copy($_) for @logs;
  put("read $began") unless grep { length $_->{rest} || exists $_->{stdout} || exists $_->{stderr} } @logs;
  select(undef, undef, undef, 0.2);
}
