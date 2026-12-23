# Third-party notices

## Linux syscall interface references

The native Btrfs interoperability layouts and request values reference Linux
v6.12 `include/uapi/linux/btrfs.h`, copyright 2007 Oracle, with SPDX identifier
`GPL-2.0 WITH Linux-syscall-note`:
<https://github.com/torvalds/linux/blob/v6.12/include/uapi/linux/btrfs.h>.
The syscall exception is recorded at
<https://github.com/torvalds/linux/blob/v6.12/LICENSES/exceptions/Linux-syscall-note>.
No kernel implementation or on-disk parser is vendored. These references do not
change the module notices below or certify a complete distribution/license inventory.

## Go module dependencies

The module dependency set includes:

- `golang.org/x/sys v0.51.0` — supplemental operating-system interfaces, including
  the candidate Darwin capture backend. Source: <https://go.googlesource.com/sys>.
- `golang.org/x/text v0.28.0` — Unicode normalization and case comparison.
  Source: <https://go.googlesource.com/text>.

Both modules carry the following license. Preserve these notices with source and
reproduce them in accompanying documentation/materials when distributing binaries.
This records these module notices, not a claim that every future artifact's full
license inventory or distribution review is complete.

---

Copyright 2009 The Go Authors.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

   * Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.
   * Redistributions in binary form must reproduce the above
copyright notice, this list of conditions and the following disclaimer
in the documentation and/or other materials provided with the
distribution.
   * Neither the name of Google LLC nor the names of its
contributors may be used to endorse or promote products derived from
this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
