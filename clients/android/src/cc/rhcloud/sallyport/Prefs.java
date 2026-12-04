package cc.rhcloud.sallyport;

import android.content.Context;
import android.content.SharedPreferences;
import android.net.Uri;

/** What the app remembers: the share link, the mode and the Brutal rate. */
final class Prefs {
    static final String KEY_LINK = "link";
    static final String KEY_MODE = "mode";
    static final String KEY_BRUTAL = "brutal";
    /** The Brutal choices in Mbps; 0 leaves sending to the server. */
    static final int[] BRUTAL_RATES = {0, 20, 50, 100, 200, 500};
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

    static int brutal(SharedPreferences p) {
        int v = p.getInt(KEY_BRUTAL, 0);
        return v < 0 || v > 10000 ? 0 : v;
    }

    /** The link's display name, or its server when it has none. */
    static String linkName(String link) {
        Uri u = Uri.parse(link);
        String name = u.getFragment();
        if (name != null && !name.isEmpty()) return name;
        return u.getHost() == null ? link : u.getHost();
    }
}
