const std = @import("std");
pub const major = 2;
pub const minor = 1;
pub const patch = 0;
pub const number = std.fmt.comptimePrint("{d}.{d}.{d}", .{ major, minor, patch });
