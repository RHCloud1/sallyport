package cc.rhcloud.sallyport;

import android.content.Context;
import android.content.SharedPreferences;
import android.net.Uri;

/** The two things the app remembers: the share link and the mode. */
final class Prefs {
    static final String KEY_LINK = "link";
    static final String KEY_MODE = "mode";
    static final String MODE_RULE = "rule";
    static final String MODE_GLOBAL = "global";

    private Prefs() {}

    static SharedPreferences get(Context c) {
        return c.getSharedPreferences("sallyport", Context.MODE_PRIVATE);
    }

    static String link(SharedPreferences p) {
        return p.getString(KEY_LINK, "");
    }

    static String mode(SharedPreferences p) {
        return MODE_GLOBAL.equals(p.getString(KEY_MODE, MODE_RULE)) ? MODE_GLOBAL : MODE_RULE;
    }

    /** The link's display name, or its server when it has none. */
    static String linkName(String link) {
        Uri u = Uri.parse(link);
        String name = u.getFragment();
        if (name != null && !name.isEmpty()) return name;
        return u.getHost() == null ? link : u.getHost();
    }
}
