//! Standard output for every command. When its reader has gone, as in
//! `logchef query … | head -1`, the command ends without a message.
//!
//! The macros below replace the ones from `std`, which panic in that case.
//! The default `SIGPIPE` action is not restored instead, because it would
//! also end the command when a server closes its connection.

use std::fmt::Arguments;
use std::io::{ErrorKind, Result, StdoutLock, Write};

/// What a shell reports for a command that `SIGPIPE` ended.
const CLOSED_PIPE_EXIT_CODE: i32 = 141;

macro_rules! print {
    ($($arg:tt)*) => { $crate::output::print(format_args!($($arg)*)) };
}

macro_rules! println {
    () => { $crate::output::print(format_args!("\n")) };
    ($($arg:tt)*) => { $crate::output::print(format_args!("{}\n", format_args!($($arg)*))) };
}

pub(crate) struct Stdout(StdoutLock<'static>);

/// Locks standard output. Use this instead of [`std::io::stdout`].
pub(crate) fn stdout() -> Stdout {
    Stdout(std::io::stdout().lock())
}

impl Write for Stdout {
    fn write(&mut self, buf: &[u8]) -> Result<usize> {
        exit_if_closed(self.0.write(buf))
    }

    fn flush(&mut self) -> Result<()> {
        exit_if_closed(self.0.flush())
    }
}

fn exit_if_closed<T>(result: Result<T>) -> Result<T> {
    if let Err(err) = &result
        && err.kind() == ErrorKind::BrokenPipe
    {
        std::process::exit(CLOSED_PIPE_EXIT_CODE);
    }
    result
}

pub(crate) fn print(text: Arguments<'_>) {
    if let Err(err) = stdout().write_fmt(text) {
        panic!("failed printing to stdout: {err}");
    }
}
