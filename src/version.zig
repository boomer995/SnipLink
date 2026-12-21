const std = @import("std");
pub const major = 2;
pub const minor = 0;
pub const patch = 2;
pub const number = if (patch == 0) std.fmt.comptimePrint("{d}.{d}", .{ major, minor }) else std.fmt.comptimePrint("{d}.{d}.{d}", .{ major, minor, patch });
